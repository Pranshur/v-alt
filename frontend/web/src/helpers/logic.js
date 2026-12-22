

// ---- tmdb ----

// The film database (TMDB): the only place V-alt's pages talk to it. Its key is the owner's, as the NAS gives it;
// everyone's V-alt uses it. Requests go from the browser straight to TMDB; nothing is sent to the NAS.
const API = "https://api.themoviedb.org/3/";

// The key, kept once it's come; while it hasn't (the NAS was off or out of reach), asked again next time rather than
// taken to be missing. "" when the NAS has none; null when the NAS couldn't be asked.
let keyKnown = "";
let keyAsking = null;
export function tmdbKey() {
  if (keyKnown) return Promise.resolve(keyKnown);
  // The NAS client is loaded when first needed, so release-name reading (titles.js) runs without it, in unit tests too.
  return (keyAsking ??= import("./state.svelte.js").then(({ get }) => get("api/suggest-key"))
    .then((d) => (keyKnown = d.key || ""))
    .catch(() => null)
    .finally(() => (keyAsking = null)));
}

// tmdb asks the film database: tmdb("tv/123", { append_to_response: "credits" }), or tmdb("discover/tv?with_genres=16"). With no key given, the owner's.
// null when there's no key; throws when TMDB can't be reached or says no (err.status: its answer).
export async function tmdb(path, params = {}, { key, signal } = {}) {
  key ??= await tmdbKey();
  if (!key) return null;
  const u = new URL(path, API);
  for (const [k, v] of Object.entries(params)) if (v !== "" && v != null) u.searchParams.set(k, v);
  u.searchParams.set("api_key", key);
  const res = await fetch(u, signal ? { signal } : undefined);
  if (!res.ok) throw Object.assign(new Error("lookup failed"), { status: res.status });
  return res.json();
}

// A picture's address: image("w342", "/abc.jpg"). "" when there's none.
export const image = (size, path) => (path ? `https://image.tmdb.org/t/p/${size}${path}` : "");

// ---- titles ----

// Torrent results come back as releases: many per film. These turn them into titles, one per film or series,
// matched to the film database (TMDB) for a poster and a description, each holding its releases as versions.

// Release names are dense: "Lanternfall.2010.2160p.UHD.BluRay.x265-GRP". Show the title, year and quality apart.
// [pattern, label, rank]: higher is better. The first match wins.
const RESOLUTIONS = [[/\b(2160p|4k|uhd)\b/i, "4K", 4], [/\b1080p\b/i, "1080p", 3], [/\b720p\b/i, "720p", 2], [/\b(480p|576p|360p|sd)\b/i, "SD", 1]];
// Where the copy came from, best first. Cinema recordings get a warning.
const SOURCES = [
  [/\bremux\b/i, "Remux", 9], [/\b(blu-?ray|bdrip|brrip|bdremux)\b/i, "Blu-ray", 8], [/\bweb-?dl\b/i, "WEB-DL", 7],
  [/\bweb-?rip\b/i, "WEBRip", 6], [/\bhdtv\b/i, "HDTV", 5], [/\bweb\b/i, "WEB-DL", 7], [/\bhdrip\b/i, "HDRip", 4], [/\b(dvdrip|dvd ?r|dvd)\b/i, "DVD", 3],
  [/\b(dvdscr|screener|scr)\b/i, "Screener", 1, true], [/\b(telecine|hdtc)\b|\bTC\b/, "Telecine", 0, true],
  [/\b([Tt]ele[Ss]ync|TELESYNC|HD-?TS|hd-?ts)\b|\bTS\b|\bPDVD\b/, "Telesync", 0, true], [/\b(cam|camrip|hd-?cam|hqcam|pre-?dvd|pre-?dvdrip)\b/i, "Cam", -1, true],
];
// Releases that play on anything, phones and browsers included, not only in VLC: judged only by what the name says is
// inside (an H.264 MP4), never by who published it. HEVC, 10-bit and cinema sound (DTS, Dolby) rule a release out.
const HARD = /\b(x265|h ?265|hevc|10 ?bit|dts|truehd|atmos|e?ac3|ddp?\d?)\b|\bdd\+/i;
const playsEverywhere = (flat) => !HARD.test(flat) && /\bmp4\b/i.test(flat) && /\b(x264|h ?264|avc)\b/i.test(flat);

// Whether an older Chromecast (gen 1–3) shows its picture, from its name: H.264 up to 1080p does (an MKV or Dolby
// sound is repackaged in minutes); HEVC, 10-bit, AV1, 4K or HDR doesn't, and the Pi can't change the picture in
// reasonable time. null: the name doesn't say.
const NO_CAST = /\b(x265|h ?265|hevc|10 ?bit|av1|2160p|4k|uhd|hdr(10)?|dv|dolby ?vision)\b/i;
const castable = (flat) => NO_CAST.test(flat) ? false : /\b(x264|h ?264|avc)\b/i.test(flat) ? true : null;
export const castRank = (d) => (d.cast === true ? 2 : d.cast === null ? 1 : 0);

export const CAM = ["Cam", "Telesync", "Telecine", "Screener"];
export const RES_ORDER = ["4K", "1080p", "720p", "SD", "Unknown"];

// Anime is numbered straight through rather than by season: "[FanSubs] Tide Seekers - 1158 (1080p)", "Tide Seekers
// EP1158", "[RawCrew] Tide Seekers  546 (TV ...)", and batches, "Tide Seekers 1043-1046". The number (and the last,
// for a batch), and where it starts in the name, so the title can be cut there. Years and resolutions aren't numbers.
const notYear = (n) => !(n >= 1900 && n <= 2099);
function animeNumber(name, flat) {
  const grouped = /^\s*\[[^\]]+\]/.test(name);
  // Said in words, in English or Spanish: "episodes 51 100", "Episodio 051", "caps 51-100".
  let m = flat.match(/\b(?:episodes?|episodios?|cap[ií]tulos?|caps?|eps)\s+(\d{1,4})(?:\s*[-~ ]\s*(\d{1,4}))?(?!\d|\s?p\b)/i);
  if (m && notYear(+m[1]) && (!m[2] || +m[2] > +m[1])) return { at: m.index, abs: +m[1], ...(m[2] ? { to: +m[2] } : {}) };
  // A batch's range in front of its name: "0051 0090 Tide Seekers BATCH".
  m = flat.match(/^\s*(\d{2,4})\s(\d{2,4})\s+(?=\D)/);
  if (m && +m[1] < +m[2] && notYear(+m[1]) && notYear(+m[2])) return { at: -1, lead: m[0].length, abs: +m[1], to: +m[2] };
  m = flat.match(/\b(\d{2,4})\s?[-~]\s?(\d{2,4})\b(?!\s?p\b)/);
  if (m && +m[1] < +m[2] && +m[2] - +m[1] < 2000 && notYear(+m[1]) && notYear(+m[2])) return { at: m.index, abs: +m[1], to: +m[2] };
  m = flat.match(/\b(\d{3,4})\s(\d{3,4})(?=\s*[[(])/);
  if (m && +m[1] < +m[2] && +m[2] - +m[1] < 200 && notYear(+m[1])) return { at: m.index, abs: +m[1], to: +m[2] };
  m = flat.match(/\bEP?\s?(\d{1,4})(?:v\d)?\b/i);
  if (m && (/\bEP/i.test(m[0]) || /^E\d+(?:v\d)?$/i.test(m[0]))) return { at: m.index, abs: +m[1] };
  m = flat.match(/\s-\s(\d{1,4})(?:v\d)?(?=\s*$|\s*[[(]|\s+\d{3,4}p\b)/);
  if (m) return { at: m.index, abs: +m[1] };
  if (grouped && (m = flat.match(/\s(\d{2,4})(?:v\d)?\s*(?=[[(])/)) && notYear(+m[1])) return { at: m.index, abs: +m[1] };
  return null;
}

export function describe(name, site = "") {
  // Adverts in front of the title, as in the library: "www.site.org - Film (2026)" or "[GRP] Film".
  const bare = name.replace(/^\s*(?:\[[^\]]*\]\s*|www\.[^\s_]+\s*(?:[-–:|]\s*)?)+/i, "");
  const flat = (bare.trim() ? bare : name).replace(/[._+]+/g, " ");
  const res = RESOLUTIONS.find(([re]) => re.test(flat));
  // Cam and friends are checked first: "HDCAM 1080p WEB" is still a cam.
  const src = SOURCES.slice(-4).find(([re]) => re.test(flat)) || SOURCES.find(([re]) => re.test(flat));
  // An episode: "S01E02", "S01 - 05", or "2x05". (The NAS reads names the same way: backend/media/titles.go, tested on
  // the same examples, backend/testdata/release-names.json.)
  const ep = flat.match(/\bS(\d{1,2})\s?E(\d{1,4})\b/i) || flat.match(/\bS(\d{1,2})\s+(?:-\s+)?(\d{1,3})(?=\s*$|\s*[[(]|\s+\d{3,4}p\b)/i) || flat.match(/\b(\d{1,2})x(\d{2,3})\b/);
  const season = flat.match(/\b(?:season (\d+)|S(\d{1,2}))\b/i);
  // The release year: one that has happened (or nearly), and the last such, as a year in a title comes first
  // ("Glass Harbour 2099 S01 2026", "Summer Girl 1984 2020").
  const year = [...flat.matchAll(/(?<=[([ ])((?:19|20)\d{2})(?=[)\] ])/g)].filter((m) => +m[1] <= new Date().getFullYear() + 1).at(-1);
  const anime = !ep && !season ? animeNumber(name, flat) : null;
  // Some episodes of a season: "S01 001 - 008", "Season 2 01-05".
  const part = !ep && season ? flat.slice(season.index).match(/^(?:season \d+|S\d{1,2})\s+(?:E|ep\s?)?(\d{1,4})\s*[-~]\s*(?:E|ep\s?)?(\d{1,4})(?!\d|\s?p\b)/i) : null;
  let cut = flat.length;
  if (anime && anime.at > 0) cut = anime.at;
  for (const m of [ep, season, year, flat.match(/\b(2160p|1080p|720p|480p|4k|uhd|web|blu-?ray|hdrip|dvdrip|x26[45]|hevc|complete)\b/i)]) if (m && m.index > 0) cut = Math.min(cut, m.index);
  const title = flat.slice(anime?.lead || 0, cut).replace(/[\s\-–[(]+$/, "").trim() || flat;
  const s = ep ? +ep[1] : season ? +(season[1] || season[2]) : anime ? 1 : 0;
  // An episode numbered straight through ("S01E1158" says the same as "1158"), or a batch of them.
  // A range after the episode ("S25E28-42", "S01E124-E136") is a pack of them.
  const epTo = ep ? +(flat.slice(ep.index + ep[0].length).match(/^\s?[-~]\s?E?(\d{1,4})\b/i)?.[1] || 0) : 0;
  const ranged = epTo > +ep?.[2];
  const absolute = anime ? anime.abs : ep && !ranged && +ep[2] >= 100 && +ep[1] <= 1 ? +ep[2] : null;
  const absTo = anime?.to || null;
  return {
    title, year: year?.[1],
    ep: ep ? `S${s} E${+ep[2]}${ranged ? `–${epTo}` : ""}` : season ? `Season ${s}` : anime ? (absTo ? `Ep ${anime.abs}–${absTo}` : `Ep ${anime.abs}`) : "",
    // For ordering episodes: season, then episode, with whole seasons before their episodes.
    epSort: ep ? s * 10000 + +ep[2] : anime ? 10000 + anime.abs : s * 10000,
    series: !!(ep || season || anime),
    // As numbers, for picking a season and its episodes: season 0 is specials; no season, null. A batch is a pack.
    season: ep || season || anime ? s : null, episode: ep && !ranged ? +ep[2] : anime && !absTo ? anime.abs : null,
    seasonPart: ranged ? [+ep[2], epTo] : part && +part[1] < +part[2] ? [+part[1], +part[2]] : null,
    absolute, absTo,
    res: res ? res[1] : "Unknown", resRank: res ? res[2] : 0, src: src ? src[1] : "Unknown", srcRank: src ? src[2] : 2,
    everywhere: playsEverywhere(flat),
    cast: castable(flat),
  };
}

// inLibrary says whether a file is in the film or series library (rather than somewhere in Files).
export const inLibrary = (p) => /^\.nas_(movies|tvshows)\//.test(p || "");

export const norm = (t) => t.toLowerCase().normalize("NFKD").replace(/[^a-z0-9]+/g, "");

// searchedFor says whether a title is what was searched for: one of the searched words (3 letters or more, not a
// number) starts a word of its name. A site's release can carry a name in its uploader's tag ("[Kaze Kun Hu]
// Ashfall 066") and still be another show. Words stay words: "glass tide" finds "The Glass and the Tide".
export function searchedFor(query, ...names) {
  const words = (t) => t.toLowerCase().normalize("NFKD").split(/[^a-z0-9]+/).filter(Boolean);
  const wanted = words(query).filter((w) => w.length >= 3 && !/^\d+$/.test(w));
  if (!wanted.length) return true;
  const have = names.flatMap((n) => words(n || ""));
  return wanted.some((w) => have.some((h) => h.startsWith(w)));
}

// A name as the sites spell it, made comparable: web leftovers decoded ("Ender&#039;s", "Ender 039 s", "&amp;"),
// "&" and "and" left out (sites write either, or drop it), apostrophes dropped. "The Princess And The Popstar",
// "The Princess & the Popstar" and "The Princess the Popstar" are one.
export const sameName = (t) => norm(String(t)
  .replace(/&(?:#0*39|#8217|rsquo|lsquo|acute|apos);?|\b0?39\b|['’`´\\]/gi, "")
  .replace(/&amp;?|\bamp\b|&|\band\b/gi, " "));

// One title per film (name and year) or series (name, as sameName reads it), from releases already described ({ r, d }). A release
// without a year joins the same name's film.
export function groupReleases(parsed) {
  const groups = new Map();
  for (const v of parsed) {
    const base = sameName(v.d.title);
    if (!base) continue;
    const key = v.d.series ? "tv:" + base : "movie:" + base + ":" + (v.d.year || "");
    if (!groups.has(key)) groups.set(key, { key, kind: v.d.series ? "tv" : "movie", title: v.d.title, year: v.d.series ? "" : v.d.year || "", versions: [] });
    groups.get(key).versions.push(v);
  }
  // Fold year-less films into the one dated film of the same name.
  for (const [key, g] of groups) {
    if (g.kind !== "movie" || g.year) continue;
    const dated = [...groups.values()].filter((o) => o !== g && o.kind === "movie" && o.year && sameName(o.title) === sameName(g.title));
    if (dated.length === 1) { dated[0].versions.push(...g.versions); groups.delete(key); }
  }
  return [...groups.values()].map(summarise);
}

export function summarise(g) {
  const seeds = g.versions.reduce((n, v) => n + (v.r.seeders || 0), 0);
  const best = g.versions.reduce((b, v) => (v.d.resRank > b.resRank ? v.d : b), { resRank: -1, res: "" });
  return { ...g, seeds, best: best.res && best.res !== "Unknown" ? best.res : "", count: g.versions.length, easy: g.versions.some((v) => v.d.everywhere) };
}

// Anime: Japanese animation, as the film database files it.
export const isAnime = (x) => x.original_language === "ja" && (x.genre_ids || (x.genres || []).map((g) => g.id)).includes(16);

// Film database lookups, remembered for this visit. A title that isn't found shows as an ordinary result.
const found = new Map();
export async function lookUp(g, key) {
  const id = g.kind + ":" + norm(g.title) + ":" + g.year;
  if (found.has(id)) return found.get(id);
  const p = (async () => {
    const tries = g.kind === "tv" ? [["tv", ""]] : g.year ? [["movie", g.year], ["movie", ""]] : [["movie", ""], ["tv", ""]];
    // The film database's search misses "The Princess And The Popstar" for "The Princess & the Popstar": an
    // "and" in a name is tried as "&" too.
    const names = /\band\b/i.test(g.title) ? [g.title, g.title.replace(/\band\b/gi, "&")] : [g.title];
    for (const [kind, year, query] of names.flatMap((q) => tries.map(([k, y]) => [k, y, q]))) {
      const d = await tmdb(`search/${kind}`, { query, include_adult: "false", year }, { key });
      const hit = (d?.results || []).find((x) => close(g.title, x.title || x.name) || close(g.title, x.original_title || x.original_name || ""));
      if (hit) {
        return {
          id: `${kind}:${hit.id}`, kind, title: hit.title || hit.name, year: (hit.release_date || hit.first_air_date || "").slice(0, 4),
          overview: hit.overview || "", rating: hit.vote_average || 0, anime: isAnime(hit), genres: hit.genre_ids || [],
          poster: image("w342", hit.poster_path), backdrop: image("w1280", hit.backdrop_path),
        };
      }
    }
    return null;
  })().catch(() => { found.delete(id); return null; });
  found.set(id, p);
  return p;
}

// Names match when one contains the other once punctuation is gone: "Sunfox" and "Sun-Fox: No Way Back" don't,
// "Sun Fox No Way Back" and "Sun-Fox: No Way Back" do. The shorter must be more than one word, or a release
// that merely starts with one ("June Lovejoy – Night Blade …") would be the film "June".
// "&" and "and" are the same word: "The Princess And The Popstar" is "The Princess & the Popstar".
function close(a, b) {
  const x = norm(a.replace(/&/g, " and ")), y = norm(b.replace(/&/g, " and "));
  if (!x || !y) return false;
  const long = (s) => s.length >= 4 && s.includes(" ");
  return x === y || (long(x) && y.startsWith(x + " ")) || (long(y) && x.startsWith(y + " "));
}

// ---- size ----

// A size for people: 1.4 GB, 820 MB.
export function bytes(n) {
  if (n < 1000) return `${Math.round(n)} B`;
  const units = ["KB", "MB", "GB", "TB"];
  let i = -1;
  do { n /= 1000; i++; } while (n >= 1000 && i < units.length - 1);
  return `${n >= 100 ? n.toFixed(0) : n.toFixed(1)} ${units[i]}`;
}

// ---- releases ----

// Choosing a download, the same on the phone and the TV: the releases of one film, season or episode, grouped by
// picture quality (what each costs in size, whether any plays everywhere or on an older Chromecast), the best of
// each quality first, and the words both screens show for them.


export const RES_NOTE = { "4K": "Sharpest picture · big files", "1080p": "Full HD · the usual pick", "720p": "HD · smaller files", SD: "Small files", Unknown: "Quality not stated" };
export const resName = (r) => (r === "Unknown" ? "Other" : r);

const bySharing = (a, b) => b.r.seeders - a.r.seeders;

// The best first: one that plays everywhere, then one an older Chromecast plays (or may), then order (the most shared).
export const rankReleases = (list, order = bySharing) =>
  list.toSorted((a, b) => b.d.everywhere - a.d.everywhere || castRank(b.d) - castRank(a.d) || order(a, b));

// A list's qualities, sharpest first, each with its releases ranked. cast: true when some play on an older
// Chromecast, false when none do, null when the names don't say.
export function qualitiesOf(list, order = bySharing) {
  return RES_ORDER.map((res) => {
    const l = list.filter((v) => v.d.res === res);
    if (!l.length) return null;
    const sizes = l.map((v) => v.r.size || 0).filter(Boolean);
    return {
      res, list: rankReleases(l, order), count: l.length, min: sizes.length ? Math.min(...sizes) : 0, max: sizes.length ? Math.max(...sizes) : 0,
      easy: l.some((v) => v.d.everywhere),
      cast: l.some((v) => v.d.cast === true) ? true : l.every((v) => v.d.cast === false) ? false : null,
    };
  }).filter(Boolean);
}

// The quality offered first: Full HD where there is one.
export const suggestedQuality = (qs) => (qs.find((q) => q.res === "1080p") || qs[0])?.res;

// The one download to take when nobody picks: the best of the suggested quality.
export const bestOf = (list, order = bySharing) => {
  const qs = qualitiesOf(list, order);
  return qs.find((q) => q.res === suggestedQuality(qs))?.list[0] || null;
};

// What a quality's downloads cost: "1.4 GB", or "1.4 GB – 2.1 GB".
export const sizeSpan = (q) => (!q.max ? "" : q.min === q.max ? bytes(q.min) : `${bytes(q.min)} – ${bytes(q.max)}`);

// How quickly a download is likely to come, by how many are sharing it: [level, words].
export const health = (n) => (n >= 50 ? ["good", "Fast"] : n >= 10 ? ["good", "Good"] : n >= 3 ? ["warning", "Slow"] : ["critical", "May not finish"]);

// Whether an older Chromecast shows it, for one download or (some) a quality's: [level, words].
export const castNote = (c, some = false) =>
  c === true ? ["good", some ? "Some play on Chromecast" : "Plays on Chromecast"] : c === false ? ["warning", "Not on older Chromecast devices"] : ["", "Chromecast: unsure"];

// ---- api ----

// Talking to V-alt. Every call to its own api/… goes through here, so each one has a time limit, can be cancelled,
// turns failures into one kind of error, and tells the app when the NAS seems gone (whenLost), which then reconnects
// by itself. poll() waits for a job on the NAS; every() repeats a refresh. Both pause while V-alt is in the background.
// Raw fetch is left only for what isn't V-alt's API: outside sites, the app's own page, and plain file contents.

export const TIMEOUT = 15_000;

export class ApiError extends Error {
  // data: V-alt's whole answer, when it said no with more than a reason.
  constructor(message, { offline = false, status = 0, unreachable = false, timeout = false, data = null } = {}) {
    super(message);
    Object.assign(this, { offline, status, unreachable, timeout, data });
  }
  // The NAS couldn't be asked (gone, restarting, too slow), as opposed to it answering "no".
  get away() {
    return this.unreachable || this.timeout || this.offline || (this.status >= 502 && this.status <= 504);
  }
}

let onLost = () => {};
export const whenLost = (fn) => { onLost = fn; };

// The network, swappable so tests can stand in for the NAS.
let net = (url, init) => fetch(url, init);
export const useNetwork = (fn) => { net = fn; };

const hidden = () => typeof document !== "undefined" && document.hidden;

// The caller's signal and a time limit, as one signal.
function limit(signal, ms) {
  const c = new AbortController();
  const stop = () => c.abort(signal.reason);
  if (signal?.aborted) stop();
  signal?.addEventListener("abort", stop, { once: true });
  const timer = ms ? setTimeout(() => c.abort(new DOMException("The NAS is taking too long.", "TimeoutError")), ms) : 0;
  return {
    signal: c.signal,
    clear() { clearTimeout(timer); },
    done() { clearTimeout(timer); signal?.removeEventListener("abort", stop); },
  };
}

// opts: headers (added to V-alt's own), signal (cancels), timeout (ms until V-alt starts answering; 0 for none),
// stream (gives back the answer's Response once it has started, for answers read as they arrive; the signal still
// cancels it), keepalive (finishes even as the page goes away).
async function call(url, init, { headers, signal, timeout = TIMEOUT, stream = false, keepalive = false } = {}) {
  const lim = limit(signal, timeout);
  let streaming = false;
  try {
    let res;
    try {
      res = await net(url, { ...init, headers: { ...init.headers, ...headers }, signal: lim.signal, keepalive });
    } catch (err) {
      throw failure(err, signal, lim.signal);
    }
    // 502–504: Tailscale reached the NAS but V-alt wasn't answering (restarting, or waiting for its drive).
    if (res.status >= 502 && res.status <= 504) onLost();
    if (stream && res.ok) { lim.clear(); streaming = true; return res; }
    let data;
    try {
      data = await res.json().catch((err) => { if (lim.signal.aborted) throw err; return {}; });
    } catch (err) {
      throw failure(err, signal, lim.signal);
    }
    if (data?.offline) onLost();
    if (!res.ok) throw new ApiError(data?.error || "Something went wrong.", { offline: !!data?.offline, status: res.status, data });
    return data;
  } finally {
    if (!streaming) lim.done();
  }
}

function failure(err, mine, limited) {
  if (mine?.aborted) return err;
  onLost();
  if (limited.aborted) return new ApiError("The NAS is taking too long.", { timeout: true });
  return new ApiError("Can't reach the NAS. Is Tailscale on?", { unreachable: true });
}

export const get = (url, opts) => call(url, { cache: "no-store", headers: {} }, opts);

export const post = (url, body, opts) =>
  call(url, { method: "POST", headers: { "Content-Type": "application/json", "X-Vault": "1" }, body: JSON.stringify(body ?? {}) }, opts);

const sleep = (ms, signal) => new Promise((resolve, reject) => {
  if (signal?.aborted) return reject(signal.reason);
  const t = setTimeout(() => { signal?.removeEventListener("abort", stop); resolve(); }, ms);
  const stop = () => { clearTimeout(t); reject(signal.reason); };
  signal?.addEventListener("abort", stop, { once: true });
});

// Waits for a job on the NAS: asks step(signal) every `every` ms until it returns something other than
// undefined/null/false, and returns that. While V-alt is in the background it doesn't ask; while the NAS is away it
// keeps asking (the app reconnects meanwhile); any other error, such as the NAS not knowing the job, ends it. After
// `within` ms of asking it gives up with "Taking too long", so nothing waits forever. Cancelling the signal ends it
// with an AbortError.
export async function poll(step, { every = 3000, within = 10 * 60_000, signal } = {}) {
  let asked = 0;
  for (;;) {
    if (signal?.aborted) throw signal.reason;
    if (!hidden()) {
      try {
        const done = await step(signal);
        if (done !== undefined && done !== null && done !== false) return done;
      } catch (err) {
        if (!(err instanceof ApiError && err.away)) throw err;
      }
      asked += every;
      if (asked >= within) throw new ApiError("Taking too long.", { timeout: true });
    }
    await sleep(every, signal);
  }
}

// Runs fn every `ms` while V-alt is on screen. Returns the stop function, so `$effect(() => every(ms, fn))` cleans up.
export function every(ms, fn) {
  const t = setInterval(() => { if (!hidden()) fn(); }, ms);
  return () => clearInterval(t);
}

// ---- power ----

// Turning the NAS off or letting go of its drive, safely, and mounting an ejected drive again: what's asked of the
// NAS, and how to tell when it's done. The NAS page shows the stages; this decides them. `net` is the NAS client
// ({ ask, post, get, poll }, see api.js and netdrives.js), `signal` ends the wait when the page closes.


// powerDown turns the NAS off ("off") or ejects its drive ("eject"). It resolves to { stage: "done" } or
// { stage: "failed", error }, or to null if the page closed (signal) or the person moved on (still() false).
export async function powerDown(kind, net, { signal, still = () => true, settle = 15000 } = {}) {
  try {
    // Turning off: the NAS is gone before it could say it's done, so only the asking is waited for; whether it went
    // is seen below. Ejecting: its answer says whether it worked.
    if (kind === "off") await net.post("api/netdrives", { action: "care", job: "poweroff" });
    else {
      const res = await net.ask({ action: "care", job: "eject" });
      if (!res.ok) return { stage: "failed", error: res.error };
    }
  } catch (err) { return { stage: "failed", error: err.message }; }
  // Turning off: done once the NAS stops answering, and a little after, for the Pi to finish shutting down.
  // A check to a Pi that has just switched off can hang rather than fail, so each gives up after 5 seconds.
  // Ejecting: V-alt restarts without the drive; done once it says ejected.
  let gone = 0;
  try {
    const end = await net.poll(async (s) => {
      if (!still()) return "left";
      let c;
      try {
        c = await net.get("api/care", { timeout: 5000, signal: s });
      } catch (err) {
        if (err?.name === "AbortError") throw err;
        if (kind === "off" && ++gone >= 3) return "gone";
        return;
      }
      gone = 0;
      const p = c.care?.power || {};
      if (p.state === "failed") return { error: p.error };
      if (kind === "eject" && p.state === "ejected") return "ejected";
    }, { every: 2000, within: 180_000, signal });
    if (end === "left") return null;
    if (end === "gone") {
      await sleep(settle);
      return still() ? { stage: "done" } : null;
    }
    if (end === "ejected") return { stage: "done" };
    return { stage: "failed", error: end.error };
  } catch (err) {
    if (err?.name === "AbortError") return null;
    return still() ? { stage: "failed", error: "The NAS didn't answer. Wait a minute before unplugging anything, then check the drive's light has stopped." } : null;
  }
}

// mountDrive brings back an ejected drive that's still plugged in. It resolves to { back: true }, { error }, or
// { slow: true } when it's taking long (the NAS carries on), or null if the page closed.
export async function mountDrive(net, { signal } = {}) {
  const res = await net.ask({ action: "care", job: "mount" });
  if (!res.ok) return { error: res.error };
  try {
    return await net.poll(async (s) => {
      const c = await net.get("api/care", { timeout: 5000, signal: s }).catch((err) => { if (err?.name === "AbortError") throw err; return null; });
      if (!c) return; // V-alt restarting with the drive
      const p = c.care?.power || {};
      if (p.state === "ejected") return { error: p.error || "The drive couldn't be mounted." };
      if (!p.state && (await net.get("api/health", { signal: s }).catch(() => null))?.storage) return { back: true };
    }, { every: 2000, within: 80_000, signal });
  } catch (err) {
    if (err?.name === "AbortError") return null;
    if (err?.timeout) return { slow: true };
    throw err;
  }
}

// ---- arcs ----

// Where a release falls in an anime's arcs (from arcsOf): an episode number straight through ("1158", or
// "S01E1158"), a season's own numbering ("S23E04", which arcs.seasons turns into one straight through), a batch
// ("1043-1046"), a whole season ("S03"), or, with no numbers at all, an arc it names ("… Swordsmith Village Arc").
// Accents written plainly: "Pokémon" is "pokemon", not "pok mon".
const flat = (s) => String(s || "").normalize("NFKD").replace(/[\u0300-\u036f]/g, "").toLowerCase().replace(/[^a-z0-9]+/g, " ").trim();
const core = (name) => flat(name).replace(/\b(arc|saga)\b/g, " ").replace(/\s+/g, " ").trim();
// The parts of the series a release names, arcs or seasons, by their own names ("Thousand Year Blood War", or an
// arc's name before its subtitle), longest first: its numbers then count from that part's start.
const names = (x) => !x.name ? [] : [...new Set([core(x.name), core(x.name.split(/\s+[-–:]\s+/)[0])])].filter((c) => c.length >= 4 && !/^season \d+$/.test(c));
function namedParts(raw, arcs) {
  if (!raw) return [];
  const text = ` ${flat(raw)} `;
  return [...arcs, ...(arcs.seasons || [])].map((x) => [x, Math.max(0, ...names(x).filter((c) => text.includes(` ${c} `)).map((c) => c.length))])
    .filter(([, len]) => len > 0).sort((a, b) => b[1] - a[1]).map(([x]) => x);
}
export function placeOf(d, arcs, raw = "") {
  const seasons = arcs.seasons || [];
  const season = (n) => seasons.find((s) => s.n === n);
  const parts = namedParts(raw, arcs);
  const inPart = d.absolute ?? d.episode;
  // Counted within the first named part it fits in ("Part 1" has 13 episodes, the whole war 50).
  const part = inPart == null ? parts[0] : parts.find((x) => (d.absTo || inPart) <= x.count);
  if (part && inPart != null) return { from: part.start + inPart - 1, to: part.start + (d.absTo || inPart) - 1 };
  if (d.absolute != null) return { from: d.absolute, to: d.absTo || d.absolute };
  if (d.season > 0 && d.episode != null) {
    const s = season(d.season);
    // A season the film database doesn't have (an old numbering, "S17E08"): only a long count says which episode.
    if (!s) return d.episode >= 100 ? { from: d.episode, to: d.episode } : null;
    // Past its season's end: numbered straight through ("S01E1158"), if the number can be; otherwise another
    // database's numbering ("Pokemon S20E110"), which isn't guessed at.
    if (d.episode > s.count) return d.season <= 1 || d.episode >= s.start ? { from: d.episode, to: d.episode } : null;
    return { from: s.start + d.episode - 1, to: s.start + d.episode - 1 };
  }
  if (d.season > 0 && season(d.season) && d.seasonPart) {
    const s = season(d.season), [a, b] = d.seasonPart;
    return b > s.count ? { from: a, to: b } : { from: s.start + a - 1, to: s.start + b - 1 };
  }
  if (d.season > 0 && season(d.season)) return { from: season(d.season).start, to: season(d.season).end };
  // The whole series in one ("Complete Series"), with no numbers of its own.
  if (d.season == null && d.episode == null && d.absolute == null && /\bcomplete\b/i.test(raw)) {
    const last = Math.max(...arcs.map((a) => a.end), ...seasons.map((x) => x.end));
    return { from: 1, to: last };
  }
  if (part && d.episode == null && d.absolute == null) return { from: part.start, to: part.end };
  return null;
}
export const arcOfEp = (arcs, n) => arcs.find((a) => n >= a.start && n <= a.end);
// The arc a release belongs to (-1: a batch spanning arcs, or no number at all).
export function arcKey(d, arcs, raw = "") {
  const p = placeOf(d, arcs, raw);
  if (!p) return -1;
  const a = arcOfEp(arcs, p.from), b = arcOfEp(arcs, p.to);
  return a && a === b ? a.n : -1;
}
// Its episode, straight through, when it's a single one; null for a batch or a whole arc.
export function arcEp(d, arcs, raw = "") {
  const p = placeOf(d, arcs, raw);
  return p && p.from === p.to && !(d.episode == null && d.absolute == null) ? p.from : null;
}
// Whether a release is of this title: its name, or its name and then one of its arcs ("Night Blade Yoru no Ken
// Entertainment District Arc S02E04"), not another show that starts the same ("Kaze Next" isn't "Kaze").
// Words around a name that don't make it another show: "Tide Seekers Eng Sub", "Tide Seekers (TV) Episodio", "[caps".
const FILLER = new Set("eng english sub subs subbed dub dubbed dual audio multi spanish latino tv capitulo capitulos episodio episodios episode episodes ep eps cap caps batch complete hd sd remastered fixed special edition the series".split(" "));
export function ofTitle(releaseTitle, names, arcs) {
  const r = flat(releaseTitle.replace(/\([^)]*\)|\[[^\]]*\]/g, " "));
  return names.filter(Boolean).map(flat).some((n) => {
    if (r === n) return true;
    if (!r.startsWith(n + " ")) return false;
    // Named after a part of the show whose own name starts with the show's ("Tokyo Ghoul:re").
    if ([...(arcs || []), ...(arcs?.seasons || [])].some((x) => { const c = core(x.name); return c.length > n.length && c.startsWith(n + " ") && (r === c || r.startsWith(c + " ")); })) return true;
    const rest = r.slice(n.length + 1);
    return rest.split(" ").every((w) => FILLER.has(w)) || [...(arcs || []), ...(arcs?.seasons || [])].some((a) => core(a.name).length >= 4 && !/^season \d+$/.test(core(a.name)) && rest.startsWith(core(a.name)));
  });
}

// ---- cast ----

// Casting to a TV with Google's Cast sender, where Chrome has it: unlike the browser's own casting, which hands the TV
// only the video, this hands it the film, its subtitles (switched on, in the size and colour chosen), and where to
// start. The TV then plays it from the NAS itself. Google's script is fetched only when someone casts.
const SDK = "https://www.gstatic.com/cv/js/sender/v1/cast_sender.js?loadCastFramework=1";
let ready = null;

// castAvailable loads the sender once; false where there's no Cast (Safari, Firefox) or it can't be fetched.
function castAvailable() {
  if (ready) return ready;
  ready = new Promise((resolve) => {
    if (!/Chrome\//.test(navigator.userAgent) || /CriOS|Edg\//.test(navigator.userAgent)) return resolve(false);
    const done = (ok) => resolve(!!ok && !!window.cast?.framework);
    window.__onGCastApiAvailable = done;
    const s = document.createElement("script");
    s.src = SDK;
    s.onerror = () => resolve(false);
    document.head.appendChild(s);
    setTimeout(() => resolve(false), 8000);
  });
  return ready;
}

const absolute = (u) => new URL(u, location.href).href;
const CONTENT = { mp4: "video/mp4", m4v: "video/mp4", mov: "video/mp4", webm: "video/webm", mkv: "video/x-matroska" };

// The look of subtitles on the TV: the size and colour chosen in the player.
function trackStyle(size, color) {
  const style = new window.chrome.cast.media.TextTrackStyle();
  style.fontScale = { s: 0.65, m: 0.8, l: 1 }[size] || 0.8;
  style.foregroundColor = color === "yellow" ? "#FFD60AFF" : "#FFFFFFFF";
  style.backgroundColor = "#00000088";
  return style;
}

// castToTV asks which TV, then plays the film there, with every subtitle file it has (tracks: [{ url, lang, name }]),
// the one at active switched on (-1: none). direct, if given, is asked once the TV is picked for a link the TV can
// reach from anywhere ({ url, tracks }, or null to use url). It says "cast", "cancelled", "failed" (the TV couldn't
// play it), or "unavailable" (use another way).
export async function castToTV({ url, name, title, tracks = [], active = -1, start = 0, poster = "", size = "m", color = "white", direct = null }) {
  if (!(await castAvailable())) return "unavailable";
  const { framework } = window.cast;
  const media = window.chrome.cast.media;
  const ctx = framework.CastContext.getInstance();
  ctx.setOptions({ receiverApplicationId: media.DEFAULT_MEDIA_RECEIVER_APP_ID, autoJoinPolicy: window.chrome.cast.AutoJoinPolicy.ORIGIN_SCOPED });
  try {
    await ctx.requestSession();
  } catch {
    return "cancelled";
  }
  const link = direct ? await direct().catch(() => null) : null;
  if (link) ({ url, tracks, active } = link);
  const info = new media.MediaInfo(absolute(url), CONTENT[(name.split(".").pop() || "").toLowerCase()] || "video/mp4");
  info.metadata = new media.MovieMediaMetadata();
  info.metadata.title = title;
  if (poster) info.metadata.images = [new window.chrome.cast.Image(absolute(poster))];
  const request = new media.LoadRequest(info);
  if (tracks.length) {
    info.tracks = tracks.map((t, i) => {
      const track = new media.Track(i + 1, media.TrackType.TEXT);
      track.trackContentId = absolute(t.url);
      track.trackContentType = "text/vtt";
      track.subtype = media.TextTrackType.SUBTITLES;
      track.name = t.name || t.lang;
      track.language = t.lang === "und" ? "" : t.lang;
      return track;
    });
    info.textTrackStyle = trackStyle(size, color);
    request.activeTrackIds = active >= 0 ? [active + 1] : [];
  }
  request.currentTime = start;
  request.autoplay = true;
  try {
    await ctx.getCurrentSession().loadMedia(request);
  } catch {
    ctx.endCurrentSession(true);
    return "failed";
  }
  return "cast";
}

// castControls follows the film on the TV and steers it: play or pause, move to a time, stop casting. onChange hears
// where it is (connected, paused, time, duration, and the TV's name) whenever that changes.
export function castControls(onChange, look = "") {
  const { framework } = window.cast;
  let lastLook = look; // the subtitles' size and colour the film was sent with
  const player = new framework.RemotePlayer();
  const ctl = new framework.RemotePlayerController(player);
  const E = framework.RemotePlayerEventType;
  const events = [E.IS_CONNECTED_CHANGED, E.IS_PAUSED_CHANGED, E.CURRENT_TIME_CHANGED, E.DURATION_CHANGED];
  const fire = () => onChange({
    connected: player.isConnected, paused: player.isPaused, time: player.currentTime, duration: player.duration,
    device: framework.CastContext.getInstance().getCurrentSession()?.getCastDevice()?.friendlyName || "the TV",
  });
  for (const e of events) ctl.addEventListener(e, fire);
  fire();
  return {
    toggle: () => ctl.playOrPause(),
    seek: (t) => { player.currentTime = t; ctl.seek(); },
    stop: () => framework.CastContext.getInstance().endCurrentSession(true),
    // Which subtitles show on the TV (-1: none), and how they look. The TV's player switches subtitles as asked, but
    // many keep the look they started with; so a new size or colour plays the film again, from where it is, in it.
    subtitles: (index, size, color) => {
      const session = framework.CastContext.getInstance().getCurrentSession();
      const ms = session?.getMediaSession();
      if (!ms) return;
      const active = index >= 0 ? [index + 1] : [];
      const look = `${size}|${color}`;
      if (look === lastLook) {
        ms.editTracksInfo(new window.chrome.cast.media.EditTracksInfoRequest(active, trackStyle(size, color)), () => {}, () => {});
        return;
      }
      lastLook = look;
      const info = ms.media;
      info.textTrackStyle = trackStyle(size, color);
      const request = new window.chrome.cast.media.LoadRequest(info);
      request.currentTime = ms.getEstimatedTime();
      request.activeTrackIds = active;
      request.autoplay = player.isPaused !== true;
      session.loadMedia(request).catch(() => {});
    },
    off: () => { for (const e of events) ctl.removeEventListener(e, fire); },
  };
}

// ---- cues ----

// Subtitles as V-alt shows them: fetched once a visit and read into lines, each with when it starts and ends.
const loaded = new Map();
const TIME = /(?:(\d+):)?(\d{1,2}):(\d{2})[.,](\d{1,3})/;
const seconds = (m) => (+(m[1] || 0)) * 3600 + +m[2] * 60 + +m[3] + +m[4].padEnd(3, "0") / 1000;

// parseCues reads WebVTT or SubRip into [start, end, text], in order of start; styling marks are left out.
function parseCues(text) {
  const out = [];
  for (const block of text.replace(/\r/g, "").split(/\n{2,}/)) {
    const lines = block.split("\n");
    const at = lines.findIndex((l) => l.includes("-->"));
    if (at < 0) continue;
    const [a, b] = lines[at].split("-->");
    const s = TIME.exec(a), e = TIME.exec(b);
    if (!s || !e) continue;
    const words = lines.slice(at + 1).join("\n").replace(/<[^>]*>/g, "").replace(/\{\\[^}]*\}/g, "").trim();
    if (words) out.push([seconds(s), seconds(e), words]);
  }
  return out.sort((x, y) => x[0] - y[0]);
}

export function loadCues(url) {
  if (!loaded.has(url)) {
    loaded.set(url, fetch(url).then((r) => {
      if (!r.ok) throw new Error("subtitles unavailable");
      return r.text();
    }).then(parseCues).catch((err) => { loaded.delete(url); throw err; }));
  }
  return loaded.get(url);
}

// ---- links ----

// How a share link is doing, in words and badges. The Shared tab and the Share sheet say the same.

export function endsText(l) {
  if (l.expired) return `ended ${new Date(l.expires * 1000).toLocaleDateString(undefined, { day: "numeric", month: "short" })}`;
  const h = (l.expires * 1000 - Date.now()) / 3600000;
  return h < 1 ? "ends within the hour" : h < 48 ? `ends in ${Math.round(h)} hours` : `ends in ${Math.round(h / 24)} days`;
}

export const opensText = (l) =>
  l.maxOpens ? `opened ${l.opens} of ${l.maxOpens}` : `opened ${l.opens} ${l.opens === 1 ? "time" : "times"}`;

// Badges, most important first: ended or used up (it no longer opens), ending within a day, and opened at all.
export function linkBadges(l) {
  const out = [];
  if (l.expired) out.push(["Expired", "bad"]);
  else if (l.usedUp) out.push(["Used up", "bad"]);
  else if (l.expires * 1000 - Date.now() < 86400000) out.push(["Ends soon", "warn"]);
  if (l.opens) out.push([`Opened ${l.opens}×`, "good"]);
  return out;
}

export const linkLive = (l) => !l.expired && !l.usedUp;

// ---- schedule ----

// When a scheduled job runs next, as people say it: "tonight at 3:00 am", "tomorrow at 4:00 am", "Sat 28 Nov at 3:00 am".
export function nextLabel(sec) {
  if (!sec) return "";
  const t = new Date(sec * 1000), now = new Date();
  const time = t.toLocaleTimeString(undefined, { hour: "numeric", minute: "2-digit" });
  if (t <= now) return "within the hour";
  const day = (d) => new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime();
  const days = Math.round((day(t) - day(now)) / 86400000);
  if (days === 0) return `${t.getHours() >= 18 || t.getHours() < 5 ? "tonight" : "today"} at ${time}`;
  if (days === 1) return `${t.getHours() < 5 ? "tonight" : "tomorrow"} at ${time}`;
  return `${t.toLocaleDateString(undefined, { weekday: "short", day: "numeric", month: "short" })} at ${time}`;
}

// An hour of the day, as this device writes times ("3 am", "15:00").
export const timeLabel = (h, m = 0) => new Date(2000, 0, 1, h, m).toLocaleTimeString(undefined, { hour: "numeric", minute: "2-digit" });
export const OFTEN = [["daily", "Daily"], ["weekly", "Weekly"], ["monthly", "Monthly"]];

// ---- looks ----

// Looks for a light strip: colours along it, split into equal parts or blended into each other, still or moving;
// and how one is drawn on the page, as the strip would show it.

export const MOTIONS = [["still", "Still"], ["flow", "Flow"], ["breathe", "Breathe"], ["jump", "Jump"], ["strobe", "Strobe"]];

// Ready-made looks, each a mix of colours and a way of moving.
export const EFFECTS = [
  { name: "Rainbow", colours: ["#ff0000", "#ff8a00", "#ffe600", "#22e05a", "#00c8ff", "#2f5bff", "#b03dff"], blend: true, motion: "still" },
  { name: "Rainbow flow", colours: ["#ff0000", "#ff8a00", "#ffe600", "#22e05a", "#00c8ff", "#2f5bff", "#b03dff"], blend: true, motion: "flow", speed: 55 },
  { name: "Sunset", colours: ["#ff2a00", "#ff6a00", "#ffae42", "#ff3d6e"], blend: true, motion: "flow", speed: 20 },
  { name: "Ocean", colours: ["#0020ff", "#0090ff", "#00e0d0", "#0050ff"], blend: true, motion: "flow", speed: 25 },
  { name: "Aurora", colours: ["#00ff88", "#00b4ff", "#7a2cff", "#00ffcc"], blend: true, motion: "flow", speed: 15 },
  { name: "Fire", colours: ["#ff1a00", "#ff5a00", "#ff9a00", "#ff3000"], blend: true, motion: "flow", speed: 70 },
  { name: "Forest", colours: ["#0f8a2a", "#5ad400", "#00b36b"], blend: true, motion: "breathe", speed: 25 },
  { name: "Neon", colours: ["#ff00c8", "#00f0ff"], blend: true, motion: "flow", speed: 40 },
  { name: "Candle", colours: ["#ff8a1a"], motion: "breathe", speed: 30 },
  { name: "Party", colours: ["#ff0000", "#00ff3c", "#0040ff", "#ffe600"], motion: "jump", speed: 60 },
  { name: "Disco", colours: ["#ff00aa", "#00e5ff", "#ffe600", "#7a00ff"], motion: "strobe", speed: 55 },
  { name: "Siren", colours: ["#ff0000", "#0030ff"], motion: "strobe", speed: 80 },
];

// Whites, warm to cool, as a bulb's colour temperatures look (about 2200 K to 6500 K).
export const WHITES = [["#ff9f45", "Candlelight"], ["#ffc287", "Warm white"], ["#ffe2c2", "Soft white"], ["#ffffff", "White"], ["#dbe7ff", "Daylight"]];

export const PRESETS = ["#ffd9a0", "#ffffff", "#ff2a1f", "#ff8a00", "#ffd400", "#2bd45a", "#00d1ff", "#0a6dff", "#9b4dff", "#ff3fa4"];

// The look as a CSS background along the strip. A flowing blend comes round to its first colour again.
export function stripCSS(look) {
  if (!look) return "#333";
  if (look.effect) return "linear-gradient(90deg, #ff0000, #ffe600, #22e05a, #00c8ff, #2f5bff, #b03dff, #ff0000)";
  const c = look.colours || [];
  if (c.length === 1) return c[0];
  if (look.blend) {
    const ring = look.motion === "flow" ? [...c, c[0]] : c;
    return `linear-gradient(90deg, ${ring.join(", ")})`;
  }
  const stops = c.map((x, i) => `${x} ${(i * 100) / c.length}% ${((i + 1) * 100) / c.length}%`);
  return `linear-gradient(90deg, ${stops.join(", ")})`;
}

// How long one round of its movement takes on the page, from its speed (1 slow to 100 fast).
export const period = (speed = 50) => `${(0.6 + ((100 - speed) / 100) * 5.4).toFixed(2)}s`;

export const sameLook = (a, b) => !!a && !!b && (a.effect || 0) === (b.effect || 0) && !!a.blend === !!b.blend && (a.motion || "still") === (b.motion || "still") && (a.colours || []).join() === (b.colours || []).join();

// ---- icons ----

// Constant strings only. File names never go through here.
export const ICONS = {
  folder: '<path d="M3 7.5A2.5 2.5 0 0 1 5.5 5h3.6a2 2 0 0 1 1.4.6l1.3 1.3a2 2 0 0 0 1.4.6h5.3A2.5 2.5 0 0 1 21 10v7.5a2.5 2.5 0 0 1-2.5 2.5h-13A2.5 2.5 0 0 1 3 17.5z"/>',
  file: '<path d="M7 3h6.5L19 8.5V19a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2z"/><path d="M13 3v6h6"/>',
  image: '<rect x="3" y="4" width="18" height="16" rx="3"/><circle cx="8.5" cy="9.5" r="1.6"/><path d="m4 17 5-4.5 3.5 3 3-2.5 4.5 4"/>',
  video: '<rect x="3" y="5" width="18" height="14" rx="3"/><path d="m10 9 5 3-5 3z"/>',
  audio: '<path d="M9 18V6l10-2v12"/><circle cx="6.5" cy="18" r="2.5"/><circle cx="16.5" cy="16" r="2.5"/>',
  pdf: '<path d="M7 3h6.5L19 8.5V19a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2z"/><path d="M13 3v6h6M8.5 13.5h7M8.5 17h5"/>',
  search: '<circle cx="11" cy="11" r="6.5"/><path d="m20 20-4.2-4.2"/>',
  plus: '<path d="M12 5v14M5 12h14"/>',
  minus: '<path d="M5 12h14"/>',
  sun: '<circle cx="12" cy="12" r="4"/><path d="M12 2.5v2M12 19.5v2M4.6 4.6l1.4 1.4M18 18l1.4 1.4M2.5 12h2M19.5 12h2M4.6 19.4L6 18M18 6l1.4-1.4"/>',
  drop: '<path d="M12 3.5c3.2 4 5.5 7.1 5.5 10a5.5 5.5 0 0 1-11 0c0-2.9 2.3-6 5.5-10z"/>',
  fan: '<circle cx="12" cy="12" r="1.6"/><path d="M12 10.4c-.6-3.2.4-6.4 3-6.9 2.4-.4 3.2 2.6.6 4.6l-3.6 2.3M13.4 12.8c3 1.1 5.2 3.6 4.3 6-.9 2.3-3.9 1.4-4.2-1.9l-.1-4.1M10.6 12.8c-2.5 2.1-5.8 2.8-7.4.8-1.5-1.9.7-4.1 3.7-2.7l3.7 1.9"/>',
  swing: '<path d="M4 9a11 11 0 0 1 16 0M7 12.5a7 7 0 0 1 10 0"/><path d="M12 16v4M9.5 18 12 20.5 14.5 18"/>',
  more: '<circle cx="5" cy="12" r="1.4" fill="currentColor" stroke="none"/><circle cx="12" cy="12" r="1.4" fill="currentColor" stroke="none"/><circle cx="19" cy="12" r="1.4" fill="currentColor" stroke="none"/>',
  close: '<path d="m6 6 12 12M18 6 6 18"/>',
  back: '<path d="m15 5-7 7 7 7"/>',
  next: '<path d="m9 5 7 7-7 7"/>',
  download: '<path d="M12 4v11m0 0 4.5-4.5M12 15l-4.5-4.5M5 20h14"/>',
  upload: '<path d="M12 16V5m0 0 4.5 4.5M12 5 7.5 9.5M5 20h14"/>',
  lock: '<rect x="5" y="10.5" width="14" height="10" rx="2.5"/><path d="M8 10.5V8a4 4 0 0 1 8 0v2.5"/>',
  trash: '<path d="M4.5 7h15M10 7V5a1 1 0 0 1 1-1h2a1 1 0 0 1 1 1v2m3 0-.8 11.5a2 2 0 0 1-2 1.5H9.8a2 2 0 0 1-2-1.5L7 7"/>',
  rename: '<path d="M4 20h4L19 9l-4-4L4 16z"/>',
  newfolder: '<path d="M3 7.5A2.5 2.5 0 0 1 5.5 5h3.6a2 2 0 0 1 1.4.6l1.3 1.3a2 2 0 0 0 1.4.6h5.3A2.5 2.5 0 0 1 21 10v7.5a2.5 2.5 0 0 1-2.5 2.5h-13A2.5 2.5 0 0 1 3 17.5z"/><path d="M12 11v5.5M9.2 13.8h5.6"/>',
  snow: '<path d="M12 2v20M3.3 7l17.4 10M3.3 17 20.7 7"/><path d="m9.2 3.6 2.8 2.2 2.8-2.2M9.2 20.4l2.8-2.2 2.8 2.2M4 10.6l3.3-.6-1-3.4M20 13.4l-3.3.6 1 3.4M6.3 17.4l1-3.4-3.3-.6M17.7 6.6l-1 3.4 3.3.6"/>',
  house: '<path d="M3.5 11 12 4l8.5 7"/><path d="M5.5 9.5V19a1.5 1.5 0 0 0 1.5 1.5h3.5v-6h3v6H17a1.5 1.5 0 0 0 1.5-1.5V9.5"/>',
  bulb: '<path d="M9 18h6M10 21h4"/><path d="M12 3a6 6 0 0 0-3.6 10.8c.6.5 1.1 1.3 1.1 2.2h5c0-.9.5-1.7 1.1-2.2A6 6 0 0 0 12 3z"/>',
  remote: '<rect x="7.5" y="2.5" width="9" height="19" rx="3"/><circle cx="12" cy="7.5" r="1.6"/><path d="M10.5 12h3M10.5 15h3M10.5 18h3"/>',
  power: '<path d="M12 3.5v8"/><path d="M6.7 6.8a7.5 7.5 0 1 0 10.6 0"/>',
  restore: '<path d="M4 12a8 8 0 1 0 2.5-5.8M4 4v4.5h4.5"/>',
  play: '<path d="M8 5.5v13l11-6.5z" fill="currentColor" stroke="none"/>',
  list: '<path d="M8.5 6.5H20M8.5 12H20M8.5 17.5H20"/><circle cx="4.5" cy="6.5" r="1" fill="currentColor" stroke="none"/><circle cx="4.5" cy="12" r="1" fill="currentColor" stroke="none"/><circle cx="4.5" cy="17.5" r="1" fill="currentColor" stroke="none"/>',
  grid: '<rect x="4" y="4" width="7" height="7" rx="1.6"/><rect x="13" y="4" width="7" height="7" rx="1.6"/><rect x="4" y="13" width="7" height="7" rx="1.6"/><rect x="13" y="13" width="7" height="7" rx="1.6"/>',
  ok: '<circle cx="12" cy="12" r="8.5"/><path d="m8.2 12.3 2.6 2.6 5-5.4"/>',
  warning: '<path d="M12 4 2.8 19.5h18.4zM12 10v4.5"/><circle cx="12" cy="17" r=".6" fill="currentColor"/>',
  critical: '<circle cx="12" cy="12" r="8.5"/><path d="M12 7.5v5.5"/><circle cx="12" cy="16" r=".6" fill="currentColor"/>',
  info: '<circle cx="12" cy="12" r="8.5"/><path d="M12 11.5V16"/><circle cx="12" cy="8.2" r=".6" fill="currentColor"/>',
  drive: '<rect x="3.5" y="5" width="17" height="14" rx="3"/><path d="M3.5 14h17"/><circle cx="16.8" cy="16.6" r=".7" fill="currentColor"/>',
  refresh: '<path d="M19.5 12a7.5 7.5 0 1 1-2.3-5.4M20 4v4.5h-4.5"/>',
  move: '<path d="M3 7.5A2.5 2.5 0 0 1 5.5 5h3.6a2 2 0 0 1 1.4.6l1.3 1.3a2 2 0 0 0 1.4.6h5.3A2.5 2.5 0 0 1 21 10v7.5a2.5 2.5 0 0 1-2.5 2.5h-13A2.5 2.5 0 0 1 3 17.5z"/><path d="M9 13.5h6m-2.2-2.3 2.3 2.3-2.3 2.3"/>',
  check: '<path d="m5.5 12.5 4.2 4.2 8.8-9.4"/>',
  sort: '<path d="M4 7h16M7 12h10M10 17h4"/>',
  all: '<rect x="4" y="4" width="16" height="16" rx="2"/><path d="m8 12.2 2.8 2.8 5.2-5.6"/>',
  star: '<path d="m12 3.6 2.6 5.3 5.8.8-4.2 4.1 1 5.8-5.2-2.7-5.2 2.7 1-5.8-4.2-4.1 5.8-.8z"/>',
  "star-on": '<path d="m12 3.6 2.6 5.3 5.8.8-4.2 4.1 1 5.8-5.2-2.7-5.2 2.7 1-5.8-4.2-4.1 5.8-.8z" fill="currentColor"/>',
  copy: '<rect x="8.5" y="8.5" width="11" height="11" rx="1.6"/><path d="M15.5 8.5V6a1.5 1.5 0 0 0-1.5-1.5H6A1.5 1.5 0 0 0 4.5 6v8A1.5 1.5 0 0 0 6 15.5h2.5"/>',
  pause: '<path d="M9 6v12M15 6v12"/>',
  resume: '<path d="M8 5.5v13l11-6.5z"/>',
  external: '<path d="M14 4.5h5.5V10M19.5 4.5 11 13M17 14v4.5a1.5 1.5 0 0 1-1.5 1.5h-10A1.5 1.5 0 0 1 4 18.5v-10A1.5 1.5 0 0 1 5.5 7H10"/>',
  chart: '<path d="M5 19.5V11M10 19.5V5M15 19.5v-6M20 19.5V8"/>',
  text: '<path d="M7 3h6.5L19 8.5V19a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2z"/><path d="M13 3v6h6M8.5 12.5h7M8.5 15.5h7M8.5 18.5h4"/>',
  link: '<path d="M10 14a4.5 4.5 0 0 0 6.4 0l3-3a4.5 4.5 0 0 0-6.4-6.4l-1.2 1.2"/><path d="M14 10a4.5 4.5 0 0 0-6.4 0l-3 3a4.5 4.5 0 0 0 6.4 6.4l1.2-1.2"/>',
  gear: '<circle cx="12" cy="12" r="8.4" stroke-width="3" stroke-dasharray="3.1 3.5" stroke-linecap="butt"/><circle cx="12" cy="12" r="6.4"/><circle cx="12" cy="12" r="2.6"/>',
  cast: '<path d="M2.5 8.5V7a2 2 0 0 1 2-2h15a2 2 0 0 1 2 2v10a2 2 0 0 1-2 2h-5.5"/><path d="M2.5 12.5a7 7 0 0 1 7 6.5"/><path d="M2.5 16a3.5 3.5 0 0 1 3.5 3"/><path d="M2.5 19h.01" stroke-width="2.6"/>',
  bolt: '<path d="M13 3 5.5 13.5H11L10 21l7.5-10.5H12z"/>',
  // VLC's cone: a title that needs VLC to play everywhere.
  cone: '<g fill="currentColor" stroke="none"><path d="M10.6 3h2.8l1.2 4.5H9.4z"/><path d="M8.9 9.5h6.2l1.1 4H7.8z"/><path d="M7.3 15.5h9.4l.9 3.3H6.4z"/><rect x="3.5" y="19.5" width="17" height="2" rx="1"/></g>',
  phone: '<rect x="7" y="2.5" width="10" height="19" rx="2.5"/><path d="M11 18.5h2"/>',
  tv: '<rect x="2.5" y="4.5" width="19" height="13" rx="2.5"/><path d="M8 21h8M12 17.5V21"/>',
  person: '<circle cx="12" cy="8.5" r="4"/><path d="M4.5 20.5a7.5 7.5 0 0 1 15 0"/>',
  users: '<circle cx="9" cy="8" r="3.5"/><path d="M2.5 20a6.5 6.5 0 0 1 13 0M16 4.6a3.5 3.5 0 0 1 0 6.8M18 14a6.5 6.5 0 0 1 3.5 6"/>',
  clock: '<circle cx="12" cy="12" r="8.5"/><path d="M12 7.5V12l3 2"/>',
  bell: '<path d="M6 16.5V11a6 6 0 1 1 12 0v5.5l1.5 2h-15zM10 21h4"/>',
  up: '<path d="M12 19V5M6 11l6-6 6 6"/>',
  down: '<path d="M12 5v14M6 13l6 6 6-6"/>',
  top: '<path d="M5 4h14M12 20V9M6 14l6-6 6 6"/>',
  grip: '<path d="M5 9h14M5 15h14"/>',
  queue: '<path d="M4 6h16M4 12h16M4 18h10"/>',
};

// A folder's own colour, picked from its name (the same on every visit and every device), so folders without
// pictures tell apart at a glance: blue, teal, violet, orange, pink, green.
export const folderHue = (name) => [212, 190, 255, 28, 330, 150][[...(name || "")].reduce((h, c) => (h * 31 + c.charCodeAt(0)) >>> 0, 7) % 6];

// ---- downloads to the NAS ----

// One reading of what's downloading to the NAS (api/torrents), for the phone's Library, the TV and their title pages.
// The app's notification reads the add-on's own summary, made by the same rules.

// onItsWay: still downloading (an error isn't on its way: it's stuck).
export const onItsWay = (t) => t.progress < 1 && !t.error;

// downloadState is how a set of downloads stands together: progress weighted by size (or averaged, sizes unknown),
// the longest time left (-1: unknown), paused when every one is, starting when none has even its file list yet.
export function downloadState(list) {
  const size = list.reduce((n, t) => n + (t.size || 0), 0);
  const going = list.filter(onItsWay);
  return {
    progress: size ? list.reduce((n, t) => n + t.progress * (t.size || 0), 0) / size : list.reduce((n, t) => n + t.progress, 0) / (list.length || 1),
    eta: going.length ? Math.max(...going.map((t) => (t.eta >= 0 ? t.eta : -1))) : -1,
    paused: list.length > 0 && list.every((t) => t.status === 0),
    starting: list.length > 0 && list.every((t) => (t.metadata ?? 1) < 1 && t.progress === 0),
    error: list.find((t) => t.error)?.error || "",
    speed: list.reduce((n, t) => n + (t.down || 0), 0),
    count: list.length,
  };
}

// arrived says whether one that was on its way has arrived since (reached 100%, or finished and left the list): the
// library then has it, to be fetched again.
export const arrived = (before, next) => before.some((t) => onItsWay(t) && (next.find((n) => n.id === t.id)?.progress ?? 1) >= 1);

// groupDownloads puts the downloads still coming (or stuck) under the titles they'll become, a series' episodes
// together; kind: "all" (or "anime"), "movie" or "tv".
export function groupDownloads(torrents, kind = "all") {
  const groups = new Map();
  for (const t of torrents) {
    const k = t.kind || "movie";
    if ((t.progress >= 1 && !t.error) || (kind !== "all" && kind !== "anime" && k !== kind)) continue;
    const d = describe(t.name);
    const key = `dl:${k}:${norm(d.title)}`;
    if (!groups.has(key)) groups.set(key, { key, kind: k, title: d.title, year: k === "movie" ? d.year || "" : "", list: [] });
    groups.get(key).list.push(t);
  }
  return [...groups.values()].map((g) => ({ ...g, ...downloadState(g.list) }));
}

// timeLeft says how long is left, in words ("" when unknown).
export function timeLeft(eta) {
  if (!(eta >= 0) || eta >= 8640000) return "";
  if (eta < 60) return "under a minute left";
  if (eta < 3600) return `${Math.round(eta / 60)} min left`;
  if (eta < 86400) return `${Math.floor(eta / 3600)} h ${Math.round((eta % 3600) / 60)} min left`;
  return "more than a day left";
}

// ---- where someone is in a title ----

// nextUp is the episode of a series (items in order) to go on with: after the last one watched, or the one under way;
// the first when none is started. placeOf(path) is where they are in one ({ watched, resumeAt }) or nothing.
export function nextUp(items, placeOf) {
  let last = -1;
  items.forEach((it, i) => { const p = placeOf(it.path); if (p && (p.watched || p.resumeAt)) last = i; });
  if (last < 0) return items[0];
  return placeOf(items[last].path)?.watched ? items[Math.min(last + 1, items.length - 1)] : items[last];
}

// placeLine says where someone is in a film or episode: "Watched", "12 min left", or "" when not started.
export function placeLine(p) {
  if (!p) return "";
  if (p.watched) return "Watched";
  return p.resumeAt ? `${Math.max(1, Math.round((p.duration - p.position) / 60))} min left` : "";
}

// ---- the download queue ----

// downloadQueue is the downloads still to come, in the order they'll be fetched: the one downloading first, then
// the queue (the torrent app's own positions), held and stuck ones in their places.
export function downloadQueue(torrents) {
  return torrents.filter((t) => t.progress < 1).toSorted((a, b) => (b.status === 4) - (a.status === 4) || (a.queue ?? 0) - (b.queue ?? 0));
}

// moved is a list with one item taken from where it was and put at a place (how the queues are rearranged).
export function moved(list, from, to) {
  const out = list.slice();
  const [it] = out.splice(from, 1);
  out.splice(Math.max(0, Math.min(to, out.length)), 0, it);
  return out;
}
