// The Android app: these same pages, with VLC built in, so films and series play on the phone whatever the file.
// In it, the page asks the app to play them; it says back how far they got, which is kept as anywhere else.
import { fileURL, get, ui } from "./data.svelte.js";

// The page and the app talk in two directions, and this is all of it:
//
// The page asks the app: app.<method>(...), on window.VaultApp (MainActivity.Bridge). Older apps lack the newer
// methods, so ask appCan("method") first:
//   version() tv() play(json) installUpdate(url) notices() setNotices(on) download(json) downloads()
//   openDownloads() about() castNow() castToggle() castOpen() connect(text) lending() setLendBattery(pct) setLendSlow(mbps)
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
  bridge.play(JSON.stringify({ ...item(e), start, langWords: ui.me?.langWords, base: new URL(".", location.href).href, queue: (e.queue || []).map(item), about: e.about || null, similar: e.similar || [] }));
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
