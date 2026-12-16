import * as uploadsModule from "./helpers/state.svelte.js";
import { mount } from "svelte";
import "./app.css";
import App from "./App.svelte";
import { app, appCan, fromApp } from "./helpers/state.svelte.js";

// On a TV (the app says so, or V-alt is opened with ?tv), all of V-alt, driven by the remote, opening on Media.
const onTV = new URLSearchParams(location.search).has("tv") || (appCan("tv") && app.tv());
if (onTV) {
  if (!location.hash || location.hash === "#/" || location.hash.startsWith("#/tv") || location.hash.startsWith("#/library")) history.replaceState(null, "", "#/files/");
  // In order: the arrows for V-alt's pages first, then the TV's frame, whose Back builds on theirs (closing a sheet
  // first) and so must be set after it.
  import("./helpers/media.svelte.js").then(({ startTV }) => {
    startTV();
    const shell = document.body.appendChild(document.createElement("div"));
    import("./components/tv/TvShell.svelte").then(({ default: TvShell }) => mount(TvShell, { target: shell }));
  });
  import("./helpers/media.svelte.js").then(({ watchForCasts }) => watchForCasts());
  // A TV stays open on V-alt for hours without coming back to it: it looks for a newer version every two minutes
  // (never while something plays), so an update is there without restarting the app.
  setInterval(() => { checkedAt = 0; newerVersion(); }, 2 * 60 * 1000);
}
// Pictures fade in as they arrive rather than popping in: every image that loads is marked, and the styles fade the
// ones that ask for it (posters, album covers). Listening from the start, before any image exists, none is missed.
// Scrolled down: headers turn into a slim dark bar with a smaller title (app.css, html.scrolled).
let scrollQueued = false;
addEventListener("scroll", () => {
  if (scrollQueued) return;
  scrollQueued = true;
  requestAnimationFrame(() => { scrollQueued = false; document.documentElement.classList.toggle("scrolled", scrollY > 24); });
}, { passive: true });
document.addEventListener("load", (e) => { if (e.target.tagName === "IMG") e.target.classList.add("loaded"); }, true);
mount(App, { target: document.getElementById("app") });

if ("serviceWorker" in navigator) navigator.serviceWorker.register("./sw.js").catch(() => {});

// A tab left open keeps the version it was opened with, so coming back to it checks the NAS for a newer one and
// reloads into it (keeping the page it was on), never while something is playing.
const running = [...document.scripts].map((x) => x.getAttribute("src") || "").find((x) => /assets\/index-[^/]+\.js$/.test(x));
let checkedAt = 0;
async function newerVersion() {
  if (document.hidden || !running || Date.now() - checkedAt < 30000) return;
  checkedAt = Date.now();
  try {
    const page = await (await fetch("./", { cache: "no-store" })).text();
    const latest = page.match(/assets\/index-[^"']+\.js/)?.[0];
    const playing = [...document.querySelectorAll("video")].some((v) => !v.paused && !v.ended);
    if (latest && !running.endsWith(latest) && !playing) location.reload();
  } catch { /* offline: the version here carries on */ }
}
document.addEventListener("visibilitychange", newerVersion);
window.addEventListener("focus", newerVersion);
// The Android app keeps the page running for days and doesn't say when it's back in front: it calls this instead,
// and the page looks every quarter of an hour as well.
fromApp("Resumed", () => { checkedAt = 0; newerVersion(); window.dispatchEvent(new Event("vault-resumed")); });
setInterval(newerVersion, 15 * 60 * 1000);

// The test suite drives uploads directly. It only runs on this machine's own loopback address.
if (location.hostname === "127.0.0.1") window.__vault = uploadsModule;
