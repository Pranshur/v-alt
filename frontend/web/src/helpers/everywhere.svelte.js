// Conversions to play everywhere, as they stand on the NAS: what's converting (how far, paused or not), what's queued
// in order, and why nothing is moving when nothing is. Everyone sees the same, so nobody asks twice.
import { get } from "./data.svelte.js";

// helpers: devices (phones lent to the NAS, the Mac) converting films' pictures for older Chromecast devices, each
// { path, stage, done, paused, why, device }.
export const conv = $state({ now: null, helpers: [], queue: [], wait: "soon", temp: null, night: false, startAt: 48, pauseAt: 54 });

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
    Object.assign(conv, { now: null, helpers: [], queue: [], wait: "soon", temp: null, night: false, startAt: 48, pauseAt: 54 }, await get("api/everywhere/status"));
    note();
  } catch {
    /* tried again shortly */
  }
  if (users) timer = setTimeout(load, conv.now || conv.helpers?.length || conv.queue.length ? 4000 : 30000);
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
  const h = (conv.helpers || []).find((x) => same(x.path, path));
  if (h) return { kind: "now", on: "helper", ...h };
  if (conv.now && same(conv.now.path, path)) return { kind: "now", ...conv.now };
  const i = conv.queue.findIndex((q) => same(q.path, path));
  return i < 0 ? null : { kind: "queued", pos: i, how: conv.queue[i].how };
}

// deviceName keeps a device's name short enough for a line.
const deviceName = (d) => (!d ? "a phone" : d.length > 16 ? d.slice(0, 15) + "…" : d);

// convLine says it in a few words: "42% · 6 min left", "Queued · drive 51°, starts at 48°", "Queued · tonight".
export function convLine(st) {
  if (!st) return "";
  // On a phone (or the Mac), for older Chromecast devices: what it's doing, or why it's waiting; then the NAS
  // adding the sound.
  if (st.on === "helper") {
    const pct = Math.floor((st.done || 0) * 100);
    const on = `On ${deviceName(st.device)}`;
    if (st.stage === "finishing") return `Finishing · ${pct}%`;
    if (st.paused) return `${on} · waiting${st.why ? `, ${st.why}` : ""}`;
    return { downloading: `${on} · fetching ${pct}%`, uploading: `${on} · sending ${pct}%` }[st.stage] || `${on} · converting ${pct}%`;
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
