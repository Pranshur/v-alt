// Downloads in the Android app, to watch with no connection. The app keeps them and tells the page
// how they're getting on; on the web (the iPad), downloading a film stays a plain file download.
import { app as bridge, appCan, fromApp } from "./app.js";
import { fileURL, thumbURL } from "./data.svelte.js";

// Apps from before downloads came in (1.3 and older) download the plain way.
export const canDownload = appCan("download");
export const offline = $state({ list: [] });

if (canDownload) {
  try { offline.list = JSON.parse(bridge.downloads()); } catch { /* none yet */ }
  fromApp("Downloads", (list) => { offline.list = list; });
}

export const downloadOf = (path) => offline.list.find((d) => d.path === path);
export const percentOf = (d) => (d?.total > 0 ? Math.floor((d.done / d.total) * 100) : 0);

const abs = (u) => (u ? new URL(u, location.href).href : "");

// Keeps a film or episode on the phone: its file, subtitles and poster, with what to call it.
export function downloadToPhone(it, { title = "", detail = "", show = "", season = 0, episode = 0, poster = "", subtitle = "" } = {}) {
  bridge.download(JSON.stringify({
    path: it.path,
    url: abs(fileURL({ path: it.path })),
    subtitleUrl: subtitle ? abs(fileURL({ path: subtitle })) : "",
    posterUrl: abs(poster || thumbURL(it.path, it.mtime)),
    title, detail, show, season, episode,
  }));
}

export const openDownloads = () => bridge.openDownloads();
