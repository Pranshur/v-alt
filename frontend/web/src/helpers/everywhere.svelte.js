// Conversions to play everywhere, as they stand on the NAS: what's converting (how far, paused or not), what's queued
// in order, and why nothing is moving when nothing is. Everyone sees the same, so nobody asks twice.
import { get } from "./data.svelte.js";

// mac: the Mac helper converting a film's picture for older Chromecast devices ({ path, stage, done, paused, why }), if it is.
export const conv = $state({ now: null, mac: null, queue: [], wait: "soon", temp: null, night: false, startAt: 48, pauseAt: 54 });

let timer = null;
let users = 0;
let last = 0;
// The pace of what's converting, from the last couple of minutes (a pause or a slow start doesn't skew it).
let samples = [];

function note() {
  const n = conv.now;
  if (!n || n.paused) return;
  const t = Date.now() / 1000;
  if (samples.length && samples[0].path !== n.path) samples = [];
  samples.push({ path: n.path, t, done: n.done || 0 });
  samples = samples.filter((s) => t - s.t <= 150);
}

// minutesLeft is how long it should take still, by the recent pace; 0 when it can't tell yet.
function minutesLeft(st) {
  const a = samples[0], b = samples.at(-1);
  if (a && b && b.t - a.t >= 20 && b.done > a.done) return Math.max(1, Math.round(((1 - st.done) * (b.t - a.t)) / (b.done - a.done) / 60));
  const spent = Date.now() / 1000 - (st.started || 0);
  return st.done > 0.05 && spent > 120 ? Math.max(1, Math.round((spent * (1 - st.done)) / st.done / 60)) : 0;
}

async function load() {
  clearTimeout(timer);
  last = Date.now();
  try {
    Object.assign(conv, { now: null, mac: null, queue: [], wait: "soon", temp: null, night: false, startAt: 48, pauseAt: 54 }, await get("api/everywhere/status"));
    note();
  } catch {
    /* tried again shortly */
  }
  if (users) timer = setTimeout(load, conv.now || conv.mac || conv.queue.length ? 4000 : 30000);
}

// watchConversions keeps the status fresh while a page shows it; the function it gives back stops that.
export function watchConversions() {
  // A page coming into view asks afresh, unless it was asked a moment ago.
  if (++users === 1 || Date.now() - last > 3000) load();
  return () => {
    if (--users === 0) clearTimeout(timer);
  };
}

// refreshConversions asks again now, as after asking for one.
export const refreshConversions = () => load();

// The same film whichever Vault asks: by its path, or its file name (a person's library may sit elsewhere).
const base = (p) => p.slice(p.lastIndexOf("/") + 1);
const same = (a, b) => a === b || base(a) === base(b);

// convOf is where a video stands: { kind: "now", done, paused, started } or { kind: "queued", pos (0 = next), how
// ("waiting" asked for by hand, "auto" nightly) }, or null.
export function convOf(path) {
  if (!path) return null;
  if (conv.mac && same(conv.mac.path, path)) return { kind: "now", on: "mac", ...conv.mac };
  if (conv.now && same(conv.now.path, path)) return { kind: "now", ...conv.now };
  const i = conv.queue.findIndex((q) => same(q.path, path));
  return i < 0 ? null : { kind: "queued", pos: i, how: conv.queue[i].how };
}

// convLine says it in a few words: "42% · 6 min left", "Queued · drive 51°, starts at 48°", "Queued · tonight".
export function convLine(st) {
  if (!st) return "";
  // On the Mac, for older Chromecast devices: what it's doing, or why it's waiting ("Mac in use", "on battery").
  if (st.on === "mac") {
    const pct = Math.floor((st.done || 0) * 100);
    if (st.paused) return `On Mac · waiting, ${st.why || "Mac busy"}`;
    return { downloading: `On Mac · fetching ${pct}%`, uploading: `On Mac · sending back ${pct}%` }[st.stage] || `On Mac · converting ${pct}%`;
  }
  if (st.kind === "now") {
    if (st.paused) return { hot: `Paused · drive ${conv.temp}°, resumes at ${conv.startAt}°`, watching: "Paused · someone's watching", previews: "Paused · making previews", disk: "Paused · drive in use" }[st.why] || "Paused · NAS busy";
    const pct = Math.floor((st.done || 0) * 100);
    const left = minutesLeft(st);
    return `Converting · ${pct}%${left ? ` · ${left} min left` : ""}`;
  }
  if (st.how === "auto" && !conv.night) return "Queued · tonight";
  if (conv.wait === "hot") return `Queued · drive ${conv.temp}°, starts at ${conv.startAt}°`;
  if (st.pos > 0 || conv.now) return `Queued · ${st.pos + (conv.now ? 1 : 0)} ahead`;
  if (conv.wait === "busy") return "Queued · someone's watching";
  return "Queued · starting";
}
