import { flushSync, tick as nextTick, onDestroy } from "svelte";
import { get, whenLost, post, poll, every, ApiError, bytes } from "./logic.js";
import { SvelteSet } from "svelte/reactivity";

// ---- motion ----

// Page and photo transitions, using the browser's own View Transitions so they stay smooth on a phone.

const reduced = () => window.matchMedia("(prefers-reduced-motion: reduce)").matches;
const canAnimate = () => !!document.startViewTransition && !reduced() && !document.hidden;

export function animate(kind, update) {
  if (!canAnimate()) { update(); return null; }
  const root = document.documentElement;
  root.dataset.nav = kind;
  const vt = document.startViewTransition(async () => {
    update();
    flushSync();
    await nextTick();
  });
  vt.finished.catch(() => {}).finally(() => { if (root.dataset.nav === kind) delete root.dataset.nav; });
  vt.ready.catch(() => {});
  // A change that fails inside the transition would vanish silently and leave the page stuck: said, at least.
  vt.updateCallbackDone.catch((err) => console.warn("[animate] " + kind + " failed: " + (err?.message || err)));
  return vt;
}

const tileImage = (path) => document.querySelector(`[data-path="${CSS.escape(path)}"] img`);

// A tile only flies if it's actually on screen.
export function visibleImage(path) {
  const img = tileImage(path);
  if (!img) return null;
  const r = img.getBoundingClientRect();
  return r.bottom > 0 && r.top < window.innerHeight ? img : null;
}

// ---- data ----

// Folders you've seen show instantly from memory, then quietly update if something changed.
// Only the app's own session holds this, and it's gone when the app closes.



export { get, post, poll, every, ApiError };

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

export { bytes };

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

// ---- app ----

// The Android app: these same pages, with VLC built in, so films and series play on the phone whatever the file.
// In it, the page asks the app to play them; it says back how far they got, which is kept as anywhere else.

// The page and the app talk in two directions, and this is all of it:
//
// The page asks the app: app.<method>(...), on window.VaultApp (MainActivity.Bridge). Older apps lack the newer
// methods, so ask appCan("method") first:
//   version() tv() play(json) installUpdate(url) notices() setNotices(on) download(json) downloads()
//   openDownloads() about() castNow() castToggle() castOpen() connect(text) lending() setLendBattery(pct) setLendSlow(mbps)
//   uploads(json) nasDownloading()
//
// The app tells the page: window.vault<Name>(...) (MainActivity.callPage), set here with fromApp(name, fn):
//   Back() -> whether the page closed something (TV remote)   Resumed()            Cast(state|null)
//   Update(state, pct)   Downloads(list)   Notices("on"|"blocked")   OpenTitle(title)
// Apps already installed call these names, so they're kept as they are.
const bridge = typeof window !== "undefined" ? window.VaultApp : undefined;
export const app = bridge || null;
export const inApp = !!bridge;
export const appCan = (method) => typeof bridge?.[method] === "function";
export const appVersion = inApp ? bridge.version() : 0;
// fromApp answers the app's call window.vault<name>(...) with fn; gives back what answered it before, to build on.
export function fromApp(name, fn) {
  const before = window["vault" + name];
  window["vault" + name] = fn;
  return before;
}
// The app is offered to Android phones; iPhones keep the web app.
export const onAndroid = typeof navigator !== "undefined" && /Android/i.test(navigator.userAgent);
export const APK = "app/vault.apk";

const abs = (p) => new URL(fileURL({ path: p }), location.href).href;

// Plays a film or episode in the app's player: from e.start (seconds) when the caller knows where, otherwise from
// where it was left (as the NAS says: resumeAt).
export async function playInApp(e) {
  let start = typeof e.start === "number" ? e.start : 0;
  if (typeof e.start !== "number") {
    try {
      start = (await get("api/progress")).items?.find((x) => x.path === e.path)?.resumeAt || 0;
    } catch { /* from the start */ }
  }
  const item = (x) => ({ url: abs(x.path), subtitle: x.subtitle ? abs(x.subtitle) : "", title: x.title || x.name || "", detail: x.detail || "", path: x.path,
    still: x.still ? new URL(x.still, location.href).href : "" });
  // langWords: the owner's languages, when known; without them the app keeps the last it was given.
  // Upright, the player shows what it is below the film, and what's next or like it.
  bridge.play(JSON.stringify({ ...item(e), start, ...(e.party ? { party: e.party } : {}), langWords: ui.me?.langWords, base: new URL(".", location.href).href, queue: (e.queue || []).map(item), about: e.about || null, similar: e.similar || [] }));
}

if (inApp) {
  document.documentElement.classList.add("in-app");
}

// The newest app on the NAS, to offer it, or an update to it.
export async function latestApp() {
  try {
    return await get("api/app");
  } catch { return null; }
}

// A light tick under the finger when something in the house switches, where the phone can (Android; iPhones' browsers
// don't allow it).
export const tick = () => { try { navigator.vibrate?.(8); } catch { /* no vibration here */ } };

// ---- router ----

// All navigation lives here, and every step you can see is one step of browser history. So Android's Back button,
// a swipe back and the on-screen back arrow always do the same predictable thing:
//   open viewer/menu -> Back closes it -> Back goes to the previous folder, at the same scroll position.


// The page's glow: the light behind the top of each page comes from what's on it. A page sets it (a poster or cover,
// shown blurred, or two colours, such as a lamp's); others get their tab's own colours (App.svelte).
export const glow = $state({ view: "", img: "", a: "", b: "" });
export function setGlow(view, g = {}) { Object.assign(glow, { view, img: "", a: "", b: "" }, g); }

export const route = $state({ view: "files", path: "", query: "", key: 0, arrived: 0, pop: false });
export const layers = $state([]);

const SCROLLS = "vault-scrolls";
let scrolls = {};
try { scrolls = JSON.parse(sessionStorage.getItem(SCROLLS) || "{}"); } catch { /* starts at the top */ }
const tabs = { files: "", photos: null, nas: null, trash: null };
let nextKey = Date.now();
let backPending = null;

function parseHash() {
  const parts = location.hash.replace(/^#\/?/, "").split("/");
  // Downloads are part of Media now; links to the old page, in older notifications, open Media.
  if (parts[0] === "downloads") parts.splice(0, parts.length, "library", "movies");
  const view = ["files", "photos", "nas", "trash", "search", "starred", "insights", "album", "browse", "sites", "mediasettings", "queue", "settings", "notifications", "people", "library", "services", "shared", "backup", "home", "private", "tv"].includes(parts[0]) ? parts[0] : "files";
  let tail = "";
  try { tail = decodeURIComponent(parts.slice(1).join("/")); } catch { /* a damaged link opens the top level */ }
  return { view, path: view === "files" || view === "album" || view === "library" || view === "mediasettings" ? tail : "", query: view === "search" || view === "browse" ? tail : "" };
}

function apply(key) {
  Object.assign(route, parseHash(), { key });
  if (route.view === "files") tabs.files = route.path;
}

function saveScroll() {
  if (!route.key) return;
  scrolls[route.key] = Math.round(window.scrollY);
  const keys = Object.keys(scrolls);
  if (keys.length > 200) for (const k of keys.slice(0, keys.length - 200)) delete scrolls[k];
  try { sessionStorage.setItem(SCROLLS, JSON.stringify(scrolls)); } catch { /* scroll memory is a convenience */ }
}

export const savedScroll = () => scrolls[route.key] || 0;

export function folderHash(p) { return "#/files/" + encodeURIComponent(p); }

export async function navigate(hash, { replace = false, from = undefined } = {}) {
  if (backPending) await backPending;
  while (layers.length) layers.pop();
  if (hash === location.hash && !replace) return;
  saveScroll();
  const key = ++nextKey;
  const state = { key, depth: 0, from: from ?? (route.view === "files" ? route.path : null) };
  if (replace) history.replaceState(state, "", hash); else history.pushState(state, "", hash);
  scrolls[key] = 0;
  animate("forward", () => {
    route.pop = false;
    apply(key);
    route.arrived++;
  });
}

export function goBack() { history.back(); }

// The arrow goes up one folder: through history if that's where you came from, keeping your place.
export function goUp() {
  const parent = route.path.includes("/") ? route.path.slice(0, route.path.lastIndexOf("/")) : "";
  if (history.state?.from === parent) history.back();
  else navigate(folderHash(parent), { replace: true, from: null });
}

export function openTab(id) {
  const active = route.view === "search" ? "files" : ["browse", "sites", "mediasettings", "queue", "library"].includes(route.view) ? "torrents" : route.view;
  if (id === active) {
    // Tapping the current tab goes to its top, as in most phone apps.
    if (id === "files" && route.path) navigate("#/files/");
    else window.scrollTo({ top: 0, behavior: "smooth" });
    return;
  }
  if (id === "files") navigate(folderHash(tabs.files));
  else if (id === "torrents") navigate("#/library/discover");
  else navigate("#/" + id);
}

// Layers are the viewer, menus and dialogs. Each one is a history step, so Back closes it first.
export async function openLayer(kind, props) {
  if (backPending) await backPending;
  const top = layers[layers.length - 1];
  const item = { kind, props, id: ++nextKey };
  // A dialog that follows a menu takes its place, so one Back press is enough.
  const lasting = (k) => k === "viewer" || k === "select" || k === "title" || k === "media" || k === "discover";
  if (top && !lasting(top.kind) && !lasting(kind)) {
    layers[layers.length - 1] = item;
    return;
  }
  layers.push(item);
  history.pushState({ key: route.key, depth: layers.length, from: history.state?.from }, "", location.hash);
}

// Closing the viewer sends the photo back to its tile.
function dropViewer(pop) {
  const top = layers[layers.length - 1];
  if (top?.kind !== "viewer") { pop(); return; }
  const shown = document.querySelector(".slide.current .zoomer");
  const path = shown?.dataset.shown;
  if (shown && visibleImage(path)) shown.style.viewTransitionName = "hero";
  const vt = animate("photo", () => {
    if (shown) shown.style.viewTransitionName = "";
    pop();
    const img = path ? visibleImage(path) : null;
    if (img) {
      img.style.viewTransitionName = "hero";
      setTimeout(() => { img.style.viewTransitionName = ""; }, 420);
    }
  });
  if (!vt && shown) shown.style.viewTransitionName = "";
}

export function closeLayer() {
  if (!layers.length) return Promise.resolve();
  dropViewer(() => layers.pop());
  backPending = new Promise((resolve) => {
    const done = () => { window.removeEventListener("popstate", done); backPending = null; resolve(); };
    window.addEventListener("popstate", done);
    history.back();
  });
  return backPending;
}

export function startRouter() {
  history.scrollRestoration = "manual";
  window.addEventListener("popstate", (e) => {
    if (backPending) return;
    const depth = e.state?.depth || 0;
    // Menus close at once. The viewer may animate first, so it's removed inside the animation.
    while (layers.length > depth && layers[layers.length - 1].kind !== "viewer") layers.pop();
    if (layers.length > depth) dropViewer(() => { while (layers.length > depth) layers.pop(); });
    const key = e.state?.key || ++nextKey;
    if (key !== route.key) {
      saveScroll();
      animate("back", () => {
        route.pop = true;
        apply(key);
        route.arrived++;
      });
    }
  });
  window.addEventListener("pagehide", saveScroll);
  document.addEventListener("visibilitychange", () => { if (document.hidden) saveScroll(); });
  const s = history.state;
  // After a reload no layer is open any more, so an entry that belonged to one is replaced by the page beneath.
  const key = s?.key || ++nextKey;
  history.replaceState({ key, depth: 0, from: s?.from ?? null }, "", location.hash || "#/files/");
  apply(key);
  route.arrived++;
}

// ---- select ----

// Multi-select. Long-press starts it, and keeping your finger down and dragging selects everything you pass over.


export const selection = new SvelteSet();
export const sel = $state({ order: [] });
let anchor = -1;
let dragBase = null;
let frame = 0;
let lastY = 0;

export const isSelecting = () => layers.some((l) => l.kind === "select");
// Browsers refuse vibration until you've tapped once, so it's only tried after that.
const buzz = (ms = 10) => { try { if (navigator.userActivation?.hasBeenActive) navigator.vibrate?.(ms); } catch { /* no vibration here */ } };

export function setOrder(entries) { sel.order = entries; }
const indexOf = (path) => sel.order.findIndex((e) => e.path === path);
export const selectedEntries = () => sel.order.filter((e) => selection.has(e.path));

export async function beginSelect(entry, { drag = false } = {}) {
  if (!isSelecting()) {
    selection.clear();
    await openLayer("select", {});
  }
  selection.add(entry.path);
  anchor = indexOf(entry.path);
  buzz();
  if (drag) startDrag();
}

export function toggle(entry) {
  if (selection.has(entry.path)) selection.delete(entry.path); else selection.add(entry.path);
  anchor = indexOf(entry.path);
  buzz(6);
  if (!selection.size) endSelect();
}

// Shift-click on a computer selects everything between.
function extendTo(entry) {
  const to = indexOf(entry.path);
  if (anchor < 0 || to < 0) return toggle(entry);
  const [a, b] = anchor < to ? [anchor, to] : [to, anchor];
  for (let i = a; i <= b; i++) selection.add(sel.order[i].path);
}

export function selectAll() {
  if (selection.size === sel.order.length) { selection.clear(); return; }
  for (const e of sel.order) selection.add(e.path);
}

export async function endSelect() {
  stopDrag();
  while (isSelecting()) await closeLayer();
  selection.clear();
}

function pathAt(x, y) {
  return document.elementFromPoint(x, y)?.closest?.("[data-path]")?.dataset.path ?? null;
}

function applyDrag(x, y) {
  const p = pathAt(x, y);
  if (p === null || !dragBase) return;
  const to = indexOf(p);
  if (to < 0 || anchor < 0) return;
  const [a, b] = anchor < to ? [anchor, to] : [to, anchor];
  const want = new Set(dragBase);
  for (let i = a; i <= b; i++) want.add(sel.order[i].path);
  let grew = false;
  for (const path of [...selection]) if (!want.has(path)) selection.delete(path);
  for (const path of want) if (!selection.has(path)) { selection.add(path); grew = true; }
  if (grew) buzz(4);
}

let lastX = 0;
function autoScroll() {
  frame = 0;
  if (!dragBase) return;
  const edge = 90, h = window.innerHeight;
  const speed = lastY < edge ? -(edge - lastY) / 4 : lastY > h - edge ? (lastY - (h - edge)) / 4 : 0;
  if (speed) {
    window.scrollBy(0, speed);
    applyDrag(lastX, lastY);
  }
  frame = requestAnimationFrame(autoScroll);
}

const onTouchMove = (ev) => {
  if (!dragBase) return;
  // Stops the page scrolling under your finger while you're selecting.
  ev.preventDefault();
  const t = ev.touches[0];
  lastX = t.clientX; lastY = t.clientY;
  applyDrag(lastX, lastY);
};
const onTouchEnd = () => stopDrag();

function startDrag() {
  dragBase = new Set(selection);
  lastY = window.innerHeight / 2;
  if (!frame) frame = requestAnimationFrame(autoScroll);
}
function stopDrag() {
  dragBase = null;
  if (frame) { cancelAnimationFrame(frame); frame = 0; }
}

document.addEventListener("touchmove", onTouchMove, { passive: false });
document.addEventListener("touchend", onTouchEnd);
document.addEventListener("touchcancel", onTouchEnd);

// Shared press handling for rows and tiles.
export function pressHandlers(entry, open) {
  let timer = null, sx = 0, sy = 0, fired = false;
  const cancel = () => { clearTimeout(timer); timer = null; };
  return {
    onpointerdown(ev) {
      fired = false;
      if (ev.pointerType === "mouse") return;
      sx = ev.clientX; sy = ev.clientY;
      timer = setTimeout(() => { timer = null; fired = true; beginSelect(entry, { drag: true }); }, 380);
    },
    onpointermove(ev) { if (timer && Math.hypot(ev.clientX - sx, ev.clientY - sy) > 9) cancel(); },
    onpointerup: cancel,
    onpointercancel: cancel,
    oncontextmenu(ev) { ev.preventDefault(); if (ev.pointerType !== "touch" && !fired && !timer) beginSelect(entry); cancel(); },
    onclick(ev) {
      if (fired) { fired = false; return; }
      if (ev.shiftKey && isSelecting()) return extendTo(entry);
      if (ev.ctrlKey || ev.metaKey) return isSelecting() ? toggle(entry) : beginSelect(entry);
      if (isSelecting()) return toggle(entry);
      open();
    },
  };
}

// ---- prefs ----

// Your choices apply everywhere and survive closing the app.
const KEY = "vault-prefs";
let saved = {};
try { saved = JSON.parse(localStorage.getItem(KEY) || "{}"); } catch { /* defaults below */ }

export const prefs = $state({ view: saved.view ?? null, sort: saved.sort ?? "name", desc: saved.desc ?? false, photosBy: saved.photosBy ?? "albums", // Albums first (a new name, so the old Timeline default isn't kept)
  // Subtitles in the player: their size (s, m, l) and colour (white or yellow).
  subSize: saved.subSize ?? "m", subColor: saved.subColor ?? "white" });

export function setPref(name, value) {
  prefs[name] = value;
  try { localStorage.setItem(KEY, JSON.stringify(prefs)); } catch { /* remembered until the app closes */ }
}

export function sorted(entries) {
  const { sort, desc } = prefs;
  const dir = desc ? -1 : 1;
  const name = (a, b) => a.name.localeCompare(b.name, undefined, { numeric: true, sensitivity: "base" });
  return [...entries].sort((a, b) => {
    if (a.dir !== b.dir) return a.dir ? -1 : 1;
    let c = 0;
    if (sort === "date") c = a.mtime - b.mtime;
    else if (sort === "size") c = a.size - b.size;
    return (c || name(a, b)) * dir;
  });
}

// ---- marks ----

// What of yours is shared with people, or out as a live link, for the badges in Files. Asked for when Files changes,
// and again after sharing.

export const marks = $state({ people: new Set(), links: new Set() });

let asked = null;
export function loadMarks(force = false) {
  if (!force && asked === ui.version) return;
  asked = ui.version;
  get("api/shared-paths")
    .then((d) => {
      marks.people = new Set(d.people);
      marks.links = new Set(d.links);
    })
    .catch(() => {});
}

// ---- uploads ----

// Uploads go in 4 MB pieces. A dropped connection, a locked phone or a NAS restart only costs the piece in flight:
// it waits, retries, and carries on from what the NAS already has. Picking the same file again also resumes.

const CHUNK = 4 << 20;
export const uploads = $state({ active: false, paused: false, waiting: false, name: "", meta: "", progress: 0, version: 0, index: 0, count: 0 });

const queue = [];
let running = false;
let current = null;
let stopping = false;
let wakeUp = null;

const wake = () => { const fn = wakeUp; wakeUp = null; fn?.(); };
const pause = (ms) => new Promise((resolve) => { wakeUp = resolve; setTimeout(() => { if (wakeUp === resolve) wake(); }, ms); });
window.addEventListener("online", wake);

export function addUploads(files, path, rels = []) {
  // A single file's name is just a name: a slash in it (Google Drive allows them) isn't a folder.
  files.forEach((file, i) => queue.push({ file, path, rel: rels[i] || file.webkitRelativePath || file.name.replace(/[\\/]/g, "-") }));
  uploads.count += files.length;
  if (!running && queue.length) run();
}

export function togglePause() {
  uploads.paused = !uploads.paused;
  if (uploads.paused) current?.abort(); else wake();
}

export function stopUploads() {
  stopping = true;
  queue.length = 0;
  current?.abort();
  wake();
}

function send(id, offset, blob, onProgress) {
  return new Promise((resolve) => {
    const x = new XMLHttpRequest();
    current = x;
    x.open("PUT", `api/upload/chunk?id=${id}&offset=${offset}`);
    x.setRequestHeader("X-Vault", "1");
    x.setRequestHeader("Content-Type", "application/octet-stream");
    x.upload.onprogress = (ev) => onProgress(ev.loaded);
    x.onload = () => { let body = {}; try { body = JSON.parse(x.responseText); } catch { /* no details */ } resolve({ status: x.status, body }); };
    x.onerror = () => resolve({ status: 0, body: {} });
    x.onabort = () => resolve({ status: -1, body: {} });
    x.timeout = 120000;
    x.ontimeout = () => resolve({ status: 0, body: {} });
    x.send(blob);
  });
}

async function withRetry(fn) {
  for (let fails = 0; ; fails++) {
    try { return await fn(); } catch (err) {
      // A full space (507) is an answer, not the NAS out of reach: said at once, not retried.
      if (stopping || (!err.unreachable && (err.status < 500 || err.status === 507))) throw err;
      uploads.waiting = true;
      uploads.meta = navigator.onLine ? "Can't reach the NAS · retrying" : "Waiting for a connection";
      await pause(Math.min(30000, 1000 * 2 ** Math.min(fails, 5)));
    }
  }
}

async function one(job) {
  const key = [job.path, job.rel, job.file.size, job.file.lastModified].join("|");
  const size = job.file.size;
  const started = await withRetry(() => post("api/upload/start", { path: job.path, rel: job.rel, size, key }));
  const { id } = started;
  let offset = started.received;
  const t0 = performance.now(), from = offset;
  const show = (at) => {
    const secs = (performance.now() - t0) / 1000;
    const rate = secs > 1 ? ` · ${bytes((at - from) / secs)}/s` : "";
    uploads.meta = `${bytes(at)} of ${bytes(size)}${rate}`;
    uploads.progress = size ? at / size : 1;
  };
  if (offset > 0) show(offset);
  for (let fails = 0; offset < size; ) {
    if (stopping) { post("api/upload/cancel", { id }).catch(() => {}); throw new Error("Upload stopped."); }
    if (uploads.paused) { uploads.meta = "Paused"; await pause(3600000); continue; }
    const end = Math.min(offset + CHUNK, size);
    const r = await send(id, offset, job.file.slice(offset, end), (loaded) => show(offset + loaded));
    if (r.status === 200 || r.status === 409) {
      offset = typeof r.body.received === "number" ? r.body.received : end;
      fails = 0;
      uploads.waiting = false;
      show(offset);
      continue;
    }
    if (r.status === -1) continue;
    if ((r.status >= 400 && r.status < 500 && r.status !== 408 && r.status !== 429) || r.status === 507) throw new Error(r.body.error || "The upload failed.");
    fails++;
    uploads.waiting = true;
    uploads.meta = navigator.onLine ? "Connection lost · retrying" : "Waiting for a connection";
    await pause(Math.min(30000, 1000 * 2 ** Math.min(fails, 5)));
  }
  return withRetry(() => post("api/upload/finish", { id }));
}

// A phone that dims mid-upload would pause the page, so the screen is kept on while files are going up.
let lock = null;
async function holdScreen(on) {
  try {
    if (on && !lock && document.visibilityState === "visible") lock = await navigator.wakeLock?.request("screen");
    if (!on) { await lock?.release(); lock = null; }
  } catch { /* the phone may simply sleep */ }
}
document.addEventListener("visibilitychange", () => { if (running && document.visibilityState === "visible") { lock = null; holdScreen(true); } });

// The app shows the uploads in a notification (which also keeps them going with the screen off): told every second.
function tellApp() {
  if (appCan("uploads")) bridge.uploads(JSON.stringify({ ...uploads }));
}

async function run() {
  running = true;
  stopping = false;
  uploads.active = true;
  uploads.index = 0;
  holdScreen(true);
  tellApp();
  const telling = setInterval(tellApp, 1000);
  let done = 0, failures = 0;
  while (queue.length) {
    const job = queue.shift();
    uploads.index++;
    uploads.name = job.rel;
    uploads.meta = "Starting";
    uploads.progress = 0;
    try { await one(job); done++; } catch (err) { failures++; if (!stopping) toast(`${job.file.name}: ${err.message}`); }
    uploads.version++;
  }
  holdScreen(false);
  uploads.active = false;
  uploads.paused = false;
  uploads.waiting = false;
  uploads.count = 0;
  running = false;
  clearInterval(telling);
  tellApp();
  if (done) toast(`${done} ${done === 1 ? "file" : "files"} uploaded${failures ? `, ${failures} failed` : ""}`);
}

// Folders dropped from a computer arrive as entries, read here with their paths kept.
export async function filesFromDrop(dt) {
  const files = [], rels = [];
  const entries = [...(dt?.items || [])].map((i) => i.webkitGetAsEntry?.()).filter(Boolean);
  if (!entries.length) {
    for (const f of dt?.files || []) { files.push(f); rels.push(f.name); }
    return { files, rels };
  }
  const readAll = (reader) => new Promise((resolve) => {
    const out = [];
    const next = () => reader.readEntries((batch) => { if (!batch.length) resolve(out); else { out.push(...batch); next(); } }, () => resolve(out));
    next();
  });
  async function walk(entry, prefix) {
    if (entry.isFile) {
      const file = await new Promise((resolve) => entry.file(resolve, () => resolve(null)));
      if (file) { files.push(file); rels.push(prefix + entry.name); }
    } else if (entry.isDirectory && !entry.name.startsWith(".")) {
      for (const child of await readAll(entry.createReader())) await walk(child, prefix + entry.name + "/");
    }
  }
  for (const e of entries) await walk(e, "");
  return { files, rels };
}

// ---- actions ----

const plural = (n, word) => `${n} ${n === 1 ? word : word + "s"}`;

// The tapped photo grows out of its tile into the viewer.
export function openViewer(items, index) {
  const list = [...items];
  const img = visibleImage(list[index].path);
  const go = () => openLayer("viewer", { items: list, index, flying: !!img });
  if (!img) { go(); return; }
  img.style.viewTransitionName = "hero";
  const vt = animate("photo", () => {
    img.style.viewTransitionName = "";
    go();
  });
  if (!vt) img.style.viewTransitionName = "";
}

const previewable = (e) => ["image", "video", "audio", "pdf", "text"].includes(e.kind);

export function openEntry(entry, media = []) {
  if (entry.dir) return navigate(folderHash(entry.path));
  // In the Android app, a video plays in its player, which plays any kind.
  if (inApp && entry.kind === "video") return void playInApp(entry);
  if (entry.kind === "image" || entry.kind === "video" || entry.kind === "audio") {
    const items = media.includes(entry) ? media : [entry];
    return openViewer(items, items.indexOf(entry));
  }
  if (previewable(entry)) return openViewer([entry], 0);
  location.href = fileURL(entry, true);
}

export const askName = (props) => openLayer("name", props);
export const askConfirm = (props) => openLayer("confirm", props);
export const showInfo = (entry) => openLayer("info", { entry });

export function saveFile(e) {
  const a = document.createElement("a");
  a.href = fileURL(e, true);
  a.download = e.name;
  document.body.append(a);
  a.click();
  a.remove();
}

// Android hands the link to VLC, which streams it through the same private connection.
// VLC opens the film from the NAS, with its subtitles if there are any (VLC's "subtitles_location").
export function vlcLink(e) {
  const url = new URL(fileURL(e), location.href);
  const subs = e.subtitle ? `S.subtitles_location=${encodeURIComponent(new URL(fileURL({ path: e.subtitle }), location.href).href)};` : "";
  return `intent://${url.host}${url.pathname}${url.search}#Intent;scheme=https;package=org.videolan.vlc;type=video/*;${subs}end`;
}

// Films and episodes play in VLC, which plays every kind of file (a browser can't play most MKVs). On Android and
// iPhone the app opens straight onto it; on a computer a one-line playlist is saved, which VLC opens.
export function playInVLC(e) {
  if (inApp) return void playInApp(e);
  const abs = (p) => new URL(fileURL({ path: p }), location.href).href;
  if (/Android/i.test(navigator.userAgent)) return void (location.href = vlcLink(e));
  if (/iPhone|iPad|iPod/i.test(navigator.userAgent) || (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1)) {
    const sub = e.subtitle ? "&sub=" + encodeURIComponent(abs(e.subtitle)) : "";
    return void (location.href = `vlc-x-callback://x-callback-url/stream?url=${encodeURIComponent(abs(e.path))}${sub}`);
  }
  const a = document.createElement("a");
  a.href = URL.createObjectURL(new Blob([`#EXTM3U\n${abs(e.path)}\n`], { type: "audio/x-mpegurl" }));
  a.download = e.name.replace(/\.[^.]+$/, "") + ".m3u";
  a.click();
  setTimeout(() => URL.revokeObjectURL(a.href), 10000);
}

// Trashing something that's shared, or sent as a link, ends that, so the NAS refuses until asked again with confirm.
const askToTrashShared = (err, name, retry) =>
  askConfirm({ title: `Move “${name}” to Trash?`, text: err.message, action: "Move to Trash", run: retry });

export async function moveToTrash(e, confirm = false) {
  // The row disappears at once, and comes back if the NAS refuses.
  const url = listURL(parentOf(e.path));
  patchList(url, (list) => list.filter((x) => x.path !== e.path));
  try {
    const res = await post("api/trash", { path: e.path, confirm });
    changed();
    toast(`"${e.name}" moved to Trash`, {
      label: "Undo",
      run: async () => {
        try { await post("api/restore", { id: res.id }); changed(); } catch (err) { failed(err); }
      },
    });
  } catch (err) {
    changed();
    if (err.status === 409) return askToTrashShared(err, e.name, () => moveToTrash(e, true));
    failed(err);
    throw err;
  }
}

export async function trashMany(entries, confirm = false) {
  let res;
  try {
    res = await post("api/trash/batch", { paths: entries.map((e) => e.path), confirm });
  } catch (err) {
    if (err.status !== 409) throw err;
    return askToTrashShared(err, entries.length === 1 ? entries[0].name : plural(entries.length, "item"), () => trashMany(entries, true));
  }
  changed();
  const n = res.ids.length;
  toast(`${plural(n, "item")} moved to Trash${res.failed ? `, ${res.failed} failed` : ""}`, {
    label: "Undo",
    run: async () => {
      try { await post("api/restore/batch", { ids: res.ids }); changed(); } catch (err) { failed(err); }
    },
  });
}

export async function moveMany(entries, dest) {
  const res = await post("api/move", { paths: entries.map((e) => e.path), dest });
  changed();
  toast(`${plural(res.moved, "item")} moved to ${dest ? baseOf(dest) : "Files"}${res.failed ? `, ${res.failed} couldn't move` : ""}`);
}

export async function copyMany(entries, dest) {
  toast(`Copying ${plural(entries.length, "item")}…`);
  const res = await post("api/copy", { paths: entries.map((e) => e.path), dest });
  changed();
  toast(`${plural(res.copied, "item")} copied to ${dest ? baseOf(dest) : "Files"}${res.failed ? `, ${res.failed} couldn't copy` : ""}`);
}

export async function setStar(entries, on) {
  await post("api/star", { paths: entries.map((e) => e.path), on });
  for (const e of entries) e.star = on;
  changed();
  toast(on ? `${plural(entries.length, "item")} starred` : `Star removed from ${plural(entries.length, "item")}`);
}

export async function downloadMany(entries) {
  if (entries.length === 1 && !entries[0].dir) return saveFile(entries[0]);
  const { id } = await post("api/zip", { paths: entries.map((e) => e.path) });
  const a = document.createElement("a");
  a.href = `api/zip?id=${id}`;
  document.body.append(a);
  a.click();
  a.remove();
  toast("Download started");
}

// Into Private, behind its PIN. The first time, there's no PIN yet: the toast leads there to set one.
export async function makePrivate(entries) {
  try {
    const res = await post("api/private/add", { paths: entries.map((e) => e.path) });
    changed();
    toast(`${plural(res.moved, "item")} made private${res.failed ? `, ${res.failed} couldn't move` : ""}`);
  } catch (err) {
    if (err.status !== 409) throw err;
    toast("Set a PIN first", { label: "Set PIN", run: () => navigate("#/private") });
  }
}

export const pickDestination = (entries, mode, then) => openLayer("picker", { entries, mode, then });

export function itemMenu(e) {
  const items = [];
  if (!e.dir) items.push({ icon: "download", label: "Download", run: () => saveFile(e) });
  items.push({ icon: "info", label: "Info", next: () => showInfo(e) });
  // The owner can get any earlier copy back from the backup.
  if (ui.me?.role !== "member") items.push({ icon: "restore", label: "Previous versions", next: () => openLayer("versions", { entry: e }) });
  // Your own files and folders can be shared, not ones shared with you or people's spaces.
  if (!/^(Shared|Users)(\/|$)/.test(e.path)) items.push({ icon: "users", label: "Share", next: () => openLayer("share", { entry: e }) });
  items.push({ icon: e.star ? "star-on" : "star", label: e.star ? "Remove star" : "Star", run: () => setStar([e], !e.star) });
  items.push({
    icon: "rename", label: "Rename", next: () => askName({
      title: "Rename", initial: e.name, action: "Rename",
      submit: async (name) => { await post("api/rename", { path: e.path, name }); changed(); },
    }),
  });
  items.push({ icon: "move", label: "Move to…", next: () => pickDestination([e], "move") });
  items.push({ icon: "copy", label: "Copy to…", next: () => pickDestination([e], "copy") });
  if (!/^(Shared|Users)(\/|$)/.test(e.path)) items.push({ icon: "lock", label: "Make private", run: () => makePrivate([e]).catch(failed) });
  items.push({ icon: "trash", label: "Move to Trash", danger: true, run: () => moveToTrash(e).catch(() => {}) });
  openLayer("sheet", { title: e.name, items });
}

function pick(path, folder) {
  const input = document.createElement("input");
  input.type = "file";
  input.multiple = true;
  if (folder) input.webkitdirectory = true;
  input.addEventListener("change", () => addUploads([...input.files], path));
  input.click();
}

export function addMenu(path) {
  openLayer("sheet", {
    title: "Add to " + (path ? baseOf(path) : "Files"),
    items: [
      { icon: "upload", label: "Upload files", run: () => pick(path, false) },
      { icon: "folder", label: "Upload a folder", run: () => pick(path, true) },
      {
        icon: "newfolder", label: "New folder", next: () => askName({
          title: "New folder", initial: "", action: "Create",
          submit: async (name) => { await post("api/mkdir", { path, name }); changed(); },
        }),
      },
    ],
  });
}

// ---- offline ----

// Downloads in the Android app, to watch with no connection. The app keeps them and tells the page
// how they're getting on; on the web (the iPad), downloading a film stays a plain file download.


// Apps from before downloads came in (1.3 and older) download the plain way.
export const canDownload = appCan("download");
export const offline = $state({ list: [] });

if (canDownload) {
  try { offline.list = JSON.parse(bridge.downloads()); } catch { /* none yet */ }
  fromApp("Downloads", (list) => { offline.list = list; });
}

export const downloadOf = (path) => offline.list.find((d) => d.path === path);
export const percentOf = (d) => (d?.total > 0 ? Math.floor((d.done / d.total) * 100) : 0);

const absURL = (u) => (u ? new URL(u, location.href).href : "");

// Keeps a film or episode on the phone: its file, subtitles and poster, with what to call it.
export function downloadToPhone(it, { title = "", detail = "", show = "", season = 0, episode = 0, poster = "", subtitle = "" } = {}) {
  bridge.download(JSON.stringify({
    path: it.path,
    url: absURL(fileURL({ path: it.path })),
    subtitleUrl: subtitle ? absURL(fileURL({ path: subtitle })) : "",
    posterUrl: absURL(poster || thumbURL(it.path, it.mtime)),
    title, detail, show, season, episode,
  }));
}

export const openDownloads = () => bridge.openDownloads();

// ---- learn ----

// Learning a remote's button: the Broadlink listens, and V-alt waits for it to hear a press.

// Starts the Broadlink listening, then waits while still() holds. Gives { state: "heard" | "timeout" | "failed" |
// "left", error }: "left" when still() stopped holding (the sheet moved on), "timeout" when nothing was pressed.
export async function hearPress(remote, still, { every = 700, signal } = {}) {
  await post("api/home/learn", { remote }, { signal });
  try {
    return await poll(async (s) => {
      if (!still()) return { state: "left" };
      const st = await get("api/home/learn", { signal: s });
      return ["heard", "timeout", "failed"].includes(st.state) ? st : undefined;
    }, { every, within: 40_000, signal });
  } catch (err) {
    if (err?.timeout) return { state: "timeout" };
    throw err;
  }
}

// ---- netdrives ----

// askNetDrives hands one request to the NAS and waits for what came of it: { ok, error, shares, drive }. The NAS's
// own jobs (mounting, backing up) can take a couple of minutes; after that it says so rather than waiting on.
export async function askNetDrives(body, signal) {
  const { request } = await post("api/netdrives", body, { signal });
  try {
    return await poll(async (s) => (await get(`api/netdrives?request=${request}`, { signal: s, timeout: 5000 })).result,
      { every: 1000, within: 150_000, signal });
  } catch (err) {
    if (err?.name === "AbortError") throw err;
    return { ok: false, error: err?.timeout ? "The NAS didn't answer in time. Try again in a minute." : err?.message || "Something went wrong." };
  }
}

// ---- backup ----

// Bringing something back from the backup: the NAS copies it back, and V-alt waits, showing how far it's got.

// restore({ path, version }) resolves with where it was put back ({ dest }) once the copy is done, and throws the
// NAS's reason if it couldn't. A big folder can take a while; after an hour it stops waiting (the NAS carries on).
export async function restore(what, { onProgress = () => {}, signal } = {}) {
  const { id, dest } = await post("api/backup/restore", what, { signal });
  try {
    return await poll(async (s) => {
      const st = await get(`api/backup/restore?id=${id}`, { signal: s });
      if (st.total) onProgress(st.done / st.total);
      if (st.state === "failed") throw new Error(st.error || "The restore didn't work.");
      if (st.state === "done") return { dest };
    }, { every: 600, within: 60 * 60_000, signal });
  } catch (err) {
    if (err?.timeout) throw new Error("The restore is still going. It carries on on the NAS; look again later.");
    throw err;
  }
}

// ---- nascare ----

// The NAS as the NAS pages show it: the health check's last reading (with whether V-alt has the drive), the network
// drives and the backup, and looking after it (self-tests, updates, power). One copy, shared by the NAS page and the
// Backup page, so each shows what the other just did.

export const nasCare = $state({
  data: null, // api/health: { health, storage, downloads, seen, now }
  error: null, // why the first reading couldn't be had
  net: null, // api/netdrives: { drives, backup, suggest }
  care: null, // api/care: self-tests, updates, power
  autoUpdates: true,
  schedule: null, // the backup's
  updateSchedule: null, // when updates run: { day (0 Sunday … 6, -1 every day), at, min, next }
  refreshing: false, // a fresh health check asked for, not in yet
});

// refreshHealth reads the health check's last reading.
export async function refreshHealth() {
  try {
    await load("api/health", (d) => { nasCare.data = d; nasCare.error = null; });
  } catch (err) { if (!nasCare.data) nasCare.error = err; }
}

// loadCare reads the network drives and the looking after.
export async function loadCare() {
  try { nasCare.net = await get("api/netdrives"); } catch {}
  try {
    const c = await get("api/care");
    nasCare.care = c.care;
    nasCare.autoUpdates = c.autoUpdates;
    nasCare.schedule = c.schedule;
    nasCare.updateSchedule = c.updateSchedule;
  } catch {}
}

// checkNow asks for a new health check and waits (up to 30 seconds) for its reading.
export async function checkNow(post) {
  nasCare.refreshing = true;
  try {
    const before = nasCare.data?.health?.collectedAt;
    await post("api/health/refresh");
    // A check takes a few seconds; the page shows it as soon as it's in.
    for (let n = 0; n < 30; n++) {
      await new Promise((r) => setTimeout(r, 1000));
      await refreshHealth();
      if (nasCare.data?.health?.collectedAt !== before) break;
    }
  } finally { nasCare.refreshing = false; }
}
