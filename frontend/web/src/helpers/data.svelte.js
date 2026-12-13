// Folders you've seen show instantly from memory, then quietly update if something changed.
// Only the app's own session holds this, and it's gone when the app closes.

import { onDestroy } from "svelte";
import { get, whenLost } from "./api.js";
export { get, post, poll, every, ApiError } from "./api.js";

const mem = new Map();
const STORE = "vault-lists";
const LIMIT = 4_000_000;

try {
  const saved = JSON.parse(sessionStorage.getItem(STORE) || "[]");
  for (const [k, v] of saved) mem.set(k, v);
} catch { /* starts empty */ }

let saveTimer;
function persist() {
  clearTimeout(saveTimer);
  saveTimer = setTimeout(() => {
    try {
      const all = [...mem];
      let text = JSON.stringify(all);
      while (text.length > LIMIT && all.length) { all.shift(); text = JSON.stringify(all); }
      sessionStorage.setItem(STORE, text);
    } catch { /* memory only, then */ }
  }, 800);
}


// A signal that ends when the page that asks for it closes, for anything it started: polls, slow calls.
export function leaving() {
  const c = new AbortController();
  onDestroy(() => c.abort());
  return c.signal;
}

export const peek = (url) => mem.get(url);

// Losing the NAS (Tailscale off, the NAS restarting, its drive not in yet) is noticed by any request that fails. Then
// V-alt asks again every few seconds, and at once when the phone comes back to it or its network changes; when the
// NAS answers, with its drive, everything shown is fetched afresh. Opened while it was away, V-alt starts over.
let lost = false;
let lostTimer = null;
whenLost(() => lostNAS());
export function lostNAS() {
  if (lost) return;
  lost = true;
  lostTimer = setInterval(() => { if (!document.hidden) askAgain(); }, 4000);
}
async function askAgain() {
  if (!lost) return;
  try {
    const res = await fetch("api/me", { cache: "no-store", signal: AbortSignal.timeout(5000) });
    if (!res.ok) return;
    const me = await res.json();
    if (!lost) return;
    lost = false;
    clearInterval(lostTimer);
    if (!ui.me || ui.me.guessed) { location.reload(); return; }
    ui.me = me;
    changed();
  } catch { /* still away */ }
}
if (typeof window !== "undefined") {
  window.addEventListener("online", askAgain);
  window.addEventListener("focus", askAgain);
  document.addEventListener("visibilitychange", () => { if (!document.hidden) askAgain(); });
}

// One request per address at a time, shared by everyone who wants it. A change made meanwhile drops that request's
// answer, because it may describe the moment before the change.
const flights = new Map();
const versions = new Map();

function shared(url) {
  let flight = flights.get(url);
  if (flight) return flight;
  const version = versions.get(url) || 0;
  flight = get(url)
    .then((data) => {
      if ((versions.get(url) || 0) === version) { mem.set(url, data); persist(); }
      return data;
    })
    .finally(() => { if (flights.get(url) === flight) flights.delete(url); });
  flights.set(url, flight);
  return flight;
}

function dropFlight(url) {
  versions.set(url, (versions.get(url) || 0) + 1);
  flights.delete(url);
}

// Gives cached data at once if there is any, then the fresh copy if it differs.
export async function load(url, onData) {
  const had = mem.get(url);
  if (had !== undefined) onData(had, true);
  const answer = await shared(url);
  const now = mem.get(url) ?? answer;
  if (JSON.stringify(now) !== JSON.stringify(had)) onData(now, false);
  return now;
}

export function prefetch(url) {
  if (mem.has(url) || flights.has(url)) return;
  shared(url).catch(() => {});
}

// After a change, so nothing shows what was just altered.
function invalidate() {
  for (const url of [...flights.keys()]) dropFlight(url);
  for (const k of [...mem.keys()]) {
    if (k.startsWith("api/photos") || k.startsWith("api/trash") || k.startsWith("api/search")) mem.delete(k);
  }
}

export function patchList(url, fn) {
  const had = mem.get(url);
  if (had) mem.set(url, { ...had, entries: fn(had.entries) });
  dropFlight(url);
  ui.patches++;
}

export const q = encodeURIComponent;
export const listURL = (p) => `api/list?path=${q(p)}`;
export const fileURL = (e, dl) => `api/file?path=${q(e.path)}${dl ? "&dl=1" : ""}`;
export const thumbURL = (p, mtime, size) => `api/thumb?path=${q(p)}&v=${mtime || 0}${size ? "&s=" + size : ""}`;
// A PDF's first page only where the NAS can draw one (it says so when the app starts).
export const canThumb = (name) => /\.(jpe?g|png|gif|mp4|m4v|mov|webm|mkv|avi|3gp)$/i.test(name) || (!!ui.me?.pdfPreviews && /\.pdf$/i.test(name));

export { bytes } from "./size.js";

export const when = (sec) => new Date(sec * 1000).toLocaleDateString(undefined, { day: "numeric", month: "short", year: "numeric" });
export const parentOf = (p) => (p.includes("/") ? p.slice(0, p.lastIndexOf("/")) : "");
export const baseOf = (p) => p.slice(p.lastIndexOf("/") + 1);

export const ui = $state({ toast: null, version: 0, patches: 0, alertLevel: null, unread: 0, me: null });
export const changed = () => { invalidate(); ui.version++; };
let toastTimer;
export function toast(message, action) {
  clearTimeout(toastTimer);
  ui.toast = { message, action, id: Date.now() };
  toastTimer = setTimeout(() => { ui.toast = null; }, action ? 7000 : 3500);
}
export const failed = (err) => toast(err?.message || "Something went wrong.");
