// The film library: the Movies and TV Shows folders as titles (films, and series with their episodes), dressed with
// posters, descriptions and ratings from the film database. The TV reads the same list from the NAS.
import { openViewer, playInVLC } from "./actions.js";
import { get, post } from "./data.svelte.js";
import { fromApp, inApp, playInApp } from "./app.js";
import { lookUp, norm } from "./titles.js";
import { openLayer } from "./router.svelte.js";
import { image, tmdb, tmdbKey } from "./tmdb.js";


// A playable entry for the viewer, from a library item.
export const asEntry = (it) => ({ path: it.path, name: it.path.split("/").pop(), kind: "video", size: it.size, mtime: it.mtime, subtitle: it.subtitle });

// playsHere says whether this browser plays a video, picture and sound (true), needs VLC (false), or can't tell yet
// (null: the NAS couldn't read the file just now). It asks the NAS what the file holds and the browser whether it
// can play exactly that.
const CONTAINERS = { mp4: "video/mp4", m4v: "video/mp4", mov: "video/mp4", webm: "video/webm", mkv: "video/x-matroska" };
const PICTURE = { h264: (f) => (/10/.test(f.profile) ? "" : "avc1.640028"), hevc: (f) => `${f.tag === "hvc1" ? "hvc1" : "hev1"}.${/10/.test(f.profile) ? "2.4" : "1.6"}.L120.90`, vp9: () => "vp09.00.10.08", av1: () => "av01.0.08M.08" };
const SOUND = { aac: "mp4a.40.2", mp3: "mp4a.69", opus: "opus", vorbis: "vorbis", flac: "flac", ac3: "ac-3", eac3: "ec-3" };
const formats = new Map();
// What this device can play, by file version, remembered on the device: a file's format doesn't change, and nor does
// what this browser plays, so it's worked out once, not every time a title is shown.
const PLAYS = "vault-plays";
let known = {};
try { known = JSON.parse(localStorage.getItem(PLAYS) || "{}"); } catch { /* worked out again this visit */ }
const playsKey = (it) => `${it.path}|${it.size || 0}|${it.mtime || 0}`;
export const knownPlaysHere = (it) => (it ? known[playsKey(it)] : undefined);
function remember(it, here) {
  known[playsKey(it)] = here;
  const keys = Object.keys(known);
  if (keys.length > 3000) for (const k of keys.slice(0, keys.length - 3000)) delete known[k];
  try { localStorage.setItem(PLAYS, JSON.stringify(known)); } catch { /* this visit only */ }
}
// formatOf is what the NAS read of a video: its picture, sound and the subtitle languages already inside it.
function formatOf(it) {
  if (!formats.has(it.path)) formats.set(it.path, get("api/media/format?path=" + encodeURIComponent(it.path)).catch(() => null));
  return formats.get(it.path);
}
export async function playsHere(it) {
  const k = knownPlaysHere(it);
  if (k !== undefined) return k;
  if (!formats.has(it.path)) formats.set(it.path, get("api/media/format?path=" + encodeURIComponent(it.path)).catch(() => null));
  const f = await formats.get(it.path);
  if (!f?.video) { formats.delete(it.path); return null; }
  const type = CONTAINERS[f?.container];
  const picture = PICTURE[f?.video]?.(f);
  const sound = f?.audio ? SOUND[f.audio] : "none";
  const here = !!type && !!picture && !!sound && document.createElement("video").canPlayType(`${type}; codecs="${picture}${sound === "none" ? "" : ", " + sound}"`) === "probably";
  remember(it, here);
  return here;
}

// playItem plays a film or episode where it will work: here when this browser plays it with its sound, otherwise in
// VLC. Nobody has to guess which. VLC keeps its own place and tells nobody, so opening it there is noted.
export async function playItem(it, entry = asEntry(it)) {
  // The Android app plays everything itself, and keeps the place as it goes.
  if (inApp) return playInApp(entry);
  if (await playsHere(it)) return openViewer([entry], 0);
  playInVLC(entry);
  post("api/progress", { path: it.path, position: 0, duration: 0, device: "vlc" }).catch(() => {});
}

// arcsOf gives an anime series' arcs, each with the episodes it spans, numbered straight through: { n, name, start,
// end, count, eps }, eps being each episode's name, picture and story when known. They're the arcs as anime sites
// show them: the film database's seasons, where it names them as arcs (Tide Seekers: First Sea … Last Isle;
// Night Blade; Star Orb Z), or else, where its seasons are just numbered (Kaze), its list of story arcs that
// are proper arcs rather than slivers of a few episodes. arcs.seasons is how the seasons number, for releases named
// "S23E04" or "S03". Any other series: its seasons, numbered the same way; arcs.anime says which it is.
const arcCache = new Map();
export function arcsOf(info) {
  const id = info?.id?.startsWith("tv:") ? info.id.slice(3) : "";
  if (!id) return Promise.resolve(null);
  if (!arcCache.has(id)) {
    arcCache.set(id, (async () => {
      const d = await tmdb(`tv/${encodeURIComponent(id)}`, { append_to_response: "episode_groups" });
      if (!d) return null;
      const anime = d.original_language === "ja" && (d.genres || []).some((g) => g.id === 16);
      let at = 0;
      const seasons = [];
      for (const s of (d.seasons || []).filter((s) => s.season_number > 0 && s.episode_count > 0).sort((a, b) => a.season_number - b.season_number)) {
        seasons.push({ n: s.season_number, name: s.name.replace(/^S\d+\s*[•·:|-]\s*/, ""), start: at + 1, end: at + s.episode_count, count: s.episode_count });
        at += s.episode_count;
      }
      // Any other series: its seasons, as they are.
      if (!anime) {
        if (!seasons.length) return null;
        const out = seasons.map((s) => ({ ...s, season: s.n }));
        out.seasons = seasons;
        return out;
      }
      // An episode's number straight through: seasons that number on from the last (Tide Seekers') or from 1.
      const absOf = (s, e) => { const x = seasons.find((y) => y.n === s); return !x ? null : e > x.count ? e : x.start + e - 1; };
      // Seasons named as arcs ("First Sea", "Smithy Village Arc"), not "Season 2" nor the show's own name.
      const named = seasons.length > 1 && seasons.filter((s) => !/^season \d+$/i.test(s.name.trim()) && norm(s.name) !== norm(d.name)).length >= seasons.length * 0.8;
      // Otherwise the story arcs that cover the whole series (not the manga's, nor ones without filler), in arcs of a
      // couple of dozen episodes rather than slivers.
      // Failing those, its own split into seasons where it keeps one (Cursed Hall: one season of 59 on the
      // page, four in its list).
      const size = (g) => Math.abs(Math.log(g.episode_count / g.group_count / 25));
      const plainName = (g) => !/manga|no filler|italian|german|spanish|espa|[^\x20-\x7e]/i.test(g.name);
      const groupsOf = named ? [] : (d.episode_groups?.results || []).filter((g) => g.group_count >= 2 && plainName(g));
      // Story arcs may stop short of a season that's newer than they are (Grey Clover's arcs end with its first
      // season): they're used as long as they cover their seasons whole, and a season they don't reach at all is
      // added after them as it is. A season they only partly cover would lose episodes, so then they aren't.
      const arcLists = groupsOf.filter((g) => (g.type === 5 || (g.type === 2 && /\barcs?\b/i.test(g.name))) && g.group_count >= 3 && g.episode_count >= at * 0.5).sort((a, b) => size(a) - size(b));
      const seasonLists = groupsOf.filter((g) => (g.type === 6 || /\bseasons?\b/i.test(g.name)) && g.episode_count >= at * 0.9).sort((a, b) => b.group_count - a.group_count);
      const fromGroup = async (meta) => {
        const g = await tmdb(`tv/episode_group/${meta.id}`).catch(() => null);
        const list = (g?.groups || []).toSorted((a, b) => a.order - b.order).map((x) => {
          const eps = new Map();
          for (const e of x.episodes || []) {
            const n = e.season_number > 0 ? absOf(e.season_number, e.episode_number) : null;
            if (n) eps.set(n, { name: e.name, overview: e.overview, runtime: e.runtime, aired: e.air_date || "", still: image("w300", e.still_path) });
          }
          const ns = [...eps.keys()];
          return ns.length ? { name: x.name, start: Math.min(...ns), end: Math.max(...ns), count: ns.length, eps } : null;
        }).filter(Boolean);
        if (list.length < 2) return null;
        const covered = new Set(list.flatMap((a) => [...a.eps.keys()]));
        const out = [...list];
        for (const x of seasons) {
          let have = 0;
          for (let n = x.start; n <= x.end; n++) if (covered.has(n)) have++;
          if (have === 0) out.push({ ...x, season: x.n });
          else if (have < x.count * 0.9) return null;
        }
        return out.sort((a, b) => a.start - b.start).map((a, i) => ({ ...a, n: i + 1 }));
      };
      let arcs = null;
      for (const meta of [...arcLists.slice(0, 2), ...seasonLists.slice(0, 1)]) {
        arcs = await fromGroup(meta);
        if (arcs) break;
      }
      // Otherwise its seasons as they are, even just one, so every anime is shown the same way.
      if (!arcs && seasons.length) arcs = seasons.map((s) => ({ ...s, season: s.n }));
      if (arcs) { arcs.seasons = seasons; arcs.anime = true; }
      return arcs;
    })().catch(() => { arcCache.delete(id); return null; }));
  }
  return arcCache.get(id);
}

// arcEpisodes gives an arc's episodes' names, pictures and stories, by number straight through.
export async function arcEpisodes(info, arc) {
  if (arc.eps) return arc.eps;
  const m = await seasonDetails(info, arc.season);
  if (!m) return null;
  return new Map([...m].map(([n, e]) => [n > arc.count ? n : arc.start + n - 1, e]));
}

// groupLibrary turns the NAS's library list into titles of one kind ("movie" or "tv"), newest first.
export function groupLibrary(entries, kind) {
  const titles = new Map();
  for (const it of entries) {
    if (it.kind !== kind) continue;
    const key = kind + ":" + norm(it.title) + ":" + (kind === "movie" ? it.year || "" : "");
    let t = titles.get(key);
    if (!t) titles.set(key, (t = { key, kind, title: it.title, year: it.year || "", items: [], added: 0 }));
    t.items.push(it);
    t.added = Math.max(t.added, it.mtime);
    if (!t.year && it.year) t.year = it.year;
  }
  const out = [...titles.values()];
  for (const t of out) t.items.sort((a, b) => (a.season || 0) - (b.season || 0) || (a.episode || 0) - (b.episode || 0));
  return out.sort((a, b) => b.added - a.added);
}

// Film database details for a title, remembered for this visit.
export async function detailsFor(t) {
  const key = await tmdbKey();
  if (!key) return null;
  return lookUp({ kind: t.kind, title: t.title, year: t.kind === "movie" ? t.year : "" }, key);
}

// A series season's episode names, descriptions and stills.
const seasons = new Map();
export function seasonDetails(info, season) {
  const id = info?.id?.startsWith("tv:") ? info.id.slice(3) : "";
  if (!id || !season) return Promise.resolve(null);
  const k = id + ":" + season;
  if (!seasons.has(k)) {
    seasons.set(k, tmdb(`tv/${encodeURIComponent(id)}/season/${season}`).catch(() => null).then((d) => {
      if (!d) return null;
      return new Map((d.episodes || []).map((e) => [e.episode_number, {
        name: e.name, overview: e.overview, runtime: e.runtime,
        still: image("w300", e.still_path), aired: e.air_date || "",
      }]));
    }).catch(() => { seasons.delete(k); return null; }));
  }
  return seasons.get(k);
}

// A film's running time, which a search doesn't include.
const runtimes = new Map();
export function runtimeOf(info) {
  const id = info?.id?.startsWith("movie:") ? info.id.slice(6) : "";
  if (!id) return Promise.resolve(0);
  if (!runtimes.has(id)) {
    runtimes.set(id, tmdb(`movie/${encodeURIComponent(id)}`).then((d) => d?.runtime || 0).catch(() => 0));
  }
  return runtimes.get(id);
}

export const hours = (min) => (min >= 60 ? `${Math.floor(min / 60)} h ${min % 60} min` : `${min} min`);

// openTitle opens a film or series from anywhere in Media (Discover's rows, More like this, search): a film already
// on the NAS opens its own page, ready to play, rather than offering to download it again. Matched as the Library
// matches: the same name and kind, and for a film the same year give or take one (Sandsea 2021 isn't Sandsea 1984).
let libraryTitles = null, libraryAt = 0;
function ownedTitles() {
  if (!libraryTitles || Date.now() - libraryAt > 60000) {
    libraryAt = Date.now();
    libraryTitles = get("api/library")
      .then((d) => [...groupLibrary(d.entries || [], "movie"), ...groupLibrary(d.entries || [], "tv")]).catch(() => []);
  }
  return libraryTitles;
}
export function ownedMatch(x, titles) {
  return titles.find((t) => t.kind === x.kind && norm(t.title) === norm(x.title) && (x.kind === "tv" || !x.year || !t.year || Math.abs(+t.year - +x.year) <= 1));
}
export async function openTitle(x, extra = {}) {
  const t = x.kind !== "tv" ? ownedMatch(x, await ownedTitles()) : null;
  if (t) openLayer("media", { title: t, info: x });
  else openLayer("discover", { item: x, ...extra });
}

// The app's player opens a title from its More like this here.
if (inApp) fromApp("OpenTitle", (x) => openTitle(x));
