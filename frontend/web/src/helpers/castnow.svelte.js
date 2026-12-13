// What's playing on a TV, in the Android app: the app follows the cast and tells the page; the page can pause it or
// open the remote. Nothing on the web (the iPad casts from its own player).
import { app as bridge, appCan, fromApp } from "./app.js";

const app = appCan("castNow") ? bridge : null;
export const cast = $state({ now: null }); // { title, device, playing, poster } or null

if (app) {
  try { cast.now = JSON.parse(app.castNow()); } catch { cast.now = null; }
  fromApp("Cast", (state) => { cast.now = state; });
}
export const castToggle = () => app?.castToggle();
export const castOpen = () => app?.castOpen();
