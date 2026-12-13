// Torrent results come back as releases: many per film. These turn them into titles, one per film or series,
// matched to the film database (TMDB) for a poster and a description, each holding its releases as versions.
import { image, tmdb } from "./tmdb.js";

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
  const flat = (bare.trim() ? bare : name).replace(/[._]+/g, " ");
  const res = RESOLUTIONS.find(([re]) => re.test(flat));
  // Cam and friends are checked first: "HDCAM 1080p WEB" is still a cam.
  const src = SOURCES.slice(-4).find(([re]) => re.test(flat)) || SOURCES.find(([re]) => re.test(flat));
  // An episode: "S01E02", "S01 - 05", or "2x05". (The NAS reads names the same way: backend/media/titles.go, tested on
  // the same examples, backend/media/testdata/release-names.json.)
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

// One title per film (name and year) or series (name), from releases already described ({ r, d }). A release
// without a year joins the same name's film.
export function groupReleases(parsed) {
  const groups = new Map();
  for (const v of parsed) {
    const base = norm(v.d.title);
    if (!base) continue;
    const key = v.d.series ? "tv:" + base : "movie:" + base + ":" + (v.d.year || "");
    if (!groups.has(key)) groups.set(key, { key, kind: v.d.series ? "tv" : "movie", title: v.d.title, year: v.d.series ? "" : v.d.year || "", versions: [] });
    groups.get(key).versions.push(v);
  }
  // Fold year-less films into the one dated film of the same name.
  for (const [key, g] of groups) {
    if (g.kind !== "movie" || g.year) continue;
    const dated = [...groups.values()].filter((o) => o !== g && o.kind === "movie" && o.year && norm(o.title) === norm(g.title));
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
    for (const [kind, year] of tries) {
      const d = await tmdb(`search/${kind}`, { query: g.title, include_adult: "false", year }, { key });
      const hit = (d?.results || []).find((x) => close(g.title, x.title || x.name) || close(g.title, x.original_title || x.original_name || ""));
      if (hit) {
        return {
          id: `${kind}:${hit.id}`, kind, title: hit.title || hit.name, year: (hit.release_date || hit.first_air_date || "").slice(0, 4),
          overview: hit.overview || "", rating: hit.vote_average || 0, anime: isAnime(hit),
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
function close(a, b) {
  const x = norm(a), y = norm(b);
  if (!x || !y) return false;
  const long = (s) => s.length >= 4 && s.includes(" ");
  return x === y || (long(x) && y.startsWith(x + " ")) || (long(y) && x.startsWith(y + " "));
}
