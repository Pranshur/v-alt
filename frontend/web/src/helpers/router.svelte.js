// All navigation lives here, and every step you can see is one step of browser history. So Android's Back button,
// a swipe back and the on-screen back arrow always do the same predictable thing:
//   open viewer/menu -> Back closes it -> Back goes to the previous folder, at the same scroll position.

import { animate, visibleImage } from "./motion.js";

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
  const view = ["files", "photos", "nas", "trash", "search", "starred", "insights", "album", "browse", "sites", "mediasettings", "notifications", "people", "library", "services", "shared", "backup", "home", "private", "tv"].includes(parts[0]) ? parts[0] : "files";
  let tail = "";
  try { tail = decodeURIComponent(parts.slice(1).join("/")); } catch { /* a damaged link opens the top level */ }
  return { view, path: view === "files" || view === "album" || view === "library" ? tail : "", query: view === "search" || view === "browse" ? tail : "" };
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
  const active = route.view === "search" ? "files" : ["browse", "sites", "mediasettings", "library"].includes(route.view) ? "torrents" : route.view;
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
