import { get, post, app as bridge, appCan, fromApp, failed, toast, playInApp, every, poll, openViewer, playInVLC, inApp, openLayer } from "./state.svelte.js";
import { image as img, tmdb, describe, groupReleases, summarise, sameName, isAnime, norm, qualitiesOf, suggestedQuality, lookUp, image, tmdbKey } from "./logic.js";

// ---- moviemode ----

// Movie mode, on a TV: when a film or episode starts, the lights that are on dim right down; back from the player,
// they come back as they were. Chosen on the TV (House), and kept on that TV only. What was dimmed is noted for the
// visit, so a reload while something plays still brings the lights back.

const KEY = "valt-movie-mode", DIMMED = "valt-movie-dimmed", LOW = 8;

export const movieMode = () => localStorage.getItem(KEY) === "1";
export const setMovieMode = (on) => localStorage.setItem(KEY, on ? "1" : "0");

const light = (id, brightness) => post("api/home/light", { light: id, brightness }).catch(() => {});

// dimForFilm dims the lights that are on (never turns one on), noting how bright each was.
export async function dimForFilm() {
  if (!movieMode() || sessionStorage.getItem(DIMMED)) return;
  try {
    const d = await get("api/home");
    const on = (d.lights || []).map((l, i) => ({ id: l.id, st: d.states?.[i] || {} })).filter((x) => x.st.on && x.st.reachable && x.st.brightness > LOW);
    if (!on.length) return;
    sessionStorage.setItem(DIMMED, JSON.stringify(on.map((x) => ({ id: x.id, b: x.st.brightness }))));
    await Promise.all(on.map((x) => light(x.id, LOW)));
  } catch { /* the house isn't answering: the film plays anyway */ }
}

// restoreAfterFilm brings back what dimForFilm dimmed.
export async function restoreAfterFilm() {
  const was = JSON.parse(sessionStorage.getItem(DIMMED) || "null");
  sessionStorage.removeItem(DIMMED);
  if (was) await Promise.all(was.map((x) => light(x.id, x.b)));
}

// ---- discover ----

// Discover: what's trending and popular in the film database, and what's like what's already on the NAS. Lists are
// fetched once a visit; nothing here is stored or sent to the NAS.



const lists = new Map();

// tmdbList returns a list from the film database as titles: { id, kind, title, year, rating, overview, poster, ... }.
export function tmdbList(path, kind = "") {
  if (!lists.has(path)) {
    lists.set(path, tmdb(path, { language: "en-US" }).then((d) => {
      if (!d) {
        lists.delete(path); // not kept: asked again once the key comes
        return [];
      }
      return asTitles(d.results, kind);
    }).catch(() => { lists.delete(path); return []; }));
  }
  return lists.get(path);
}

// The film database's results as titles; people and titles without a poster are left out.
function asTitles(results, kind) {
  return (results || [])
    .filter((x) => (kind || x.media_type) !== "person" && x.poster_path)
    .map((x) => {
      const k = kind || x.media_type;
      return {
        id: `${k}:${x.id}`, kind: k, title: x.title || x.name, year: (x.release_date || x.first_air_date || "").slice(0, 4),
        rating: x.vote_average || 0, overview: x.overview || "", anime: isAnime(x), genres: x.genre_ids || [],
        poster: img("w342", x.poster_path), posterLarge: img("w780", x.poster_path), backdrop: img("w1280", x.backdrop_path),
      };
    });
}

// tmdbSearch finds films and series by name, as titles (not kept: each search is asked afresh).
export async function tmdbSearch(q, signal) {
  const d = await tmdb("search/multi", { query: q, include_adult: "false", language: "en-US" }, { signal });
  return asTitles(d?.results).filter((x) => x.kind === "movie" || x.kind === "tv");
}

// tmdbDetails adds what a title page shows: running time, genres, tagline, cast, a trailer and more like it.
const details = new Map();
export function tmdbDetails(item) {
  if (!details.has(item.id)) {
    const [kind, id] = item.id.split(":");
    details.set(item.id, tmdb(`${kind}/${id}`, { language: "en-US", append_to_response: "credits,videos,recommendations,images", include_image_language: "en,null" }).then((d) => {
      if (!d) {
        details.delete(item.id);
        return null;
      }
      const video = (d.videos?.results || []).find((v) => v.site === "YouTube" && v.type === "Trailer") || (d.videos?.results || []).find((v) => v.site === "YouTube");
      return {
        runtime: d.runtime || d.episode_run_time?.[0] || 0, anime: isAnime(d),
        seasons: d.number_of_seasons || 0, airing: d.in_production === true || d.status === "Returning Series",
        genres: (d.genres || []).map((g) => g.name).slice(0, 3),
        tagline: d.tagline || "",
        // The title's own lettering (a see-through picture), English first: a title page shows it instead of plain type.
        logo: img("w500", ((d.images?.logos || []).find((l) => l.iso_639_1 === "en") || (d.images?.logos || [])[0])?.file_path),
        cast: (d.credits?.cast || []).slice(0, 12).map((c) => ({ name: c.name, role: c.character || "", photo: img("w185", c.profile_path) })),
        trailer: video ? `https://www.youtube.com/watch?v=${encodeURIComponent(video.key)}` : "",
        similar: (d.recommendations?.results || []).filter((x) => x.poster_path).slice(0, 15).map((x) => ({
          id: `${kind}:${x.id}`, kind, title: x.title || x.name, year: (x.release_date || x.first_air_date || "").slice(0, 4),
          rating: x.vote_average || 0, overview: x.overview || "", anime: isAnime(x), genres: x.genre_ids || [],
          poster: img("w342", x.poster_path), posterLarge: img("w780", x.poster_path), backdrop: img("w1280", x.backdrop_path),
        })),
      };
    }).catch(() => { details.delete(item.id); return null; }));
  }
  return details.get(item.id);
}

// findReleases runs the usual download search for one title and waits for every site to answer.
// scope: "anime" searches the anime sites, "general" the others. onSome, if given, hears what's in so far each time a
// site answers, so a slow site doesn't hold up the first choices.
export async function findReleases(q, kind, also = [], scope = "general", onSome = null) {
  const params = new URLSearchParams({ q, kind, stream: "1", scope });
  for (const a of also) params.append("also", a);
  const res = await get(`api/torrent-search?${params}`, { stream: true, timeout: 30_000 });
  const byTorrent = new Map();
  const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
  let buf = "";
  for (;;) {
    const { value, done } = await reader.read();
    if (done) break;
    buf += value;
    for (let i; (i = buf.indexOf("\n")) >= 0;) {
      const line = buf.slice(0, i).trim();
      buf = buf.slice(i + 1);
      if (!line) continue;
      const m = JSON.parse(line);
      for (const r of m.type === "results" ? m.results || [] : []) {
        const k = r.hash || r.link;
        if (!byTorrent.has(k) || r.seeders > byTorrent.get(k).seeders) byTorrent.set(k, r);
      }
      if (onSome && m.type === "results" && m.results?.length) onSome([...byTorrent.values()]);
    }
  }
  return [...byTorrent.values()];
}

// findTitle runs the usual search for one film or series someone searched for, and keeps every release that is it:
// the same name however a site spells it, and a film's year give or take one (discs often carry the year after),
// or none. All of them, as one group: the sites' many spellings of one film are one film. null when there are none.
// onSome, if given, hears the group so far as sites answer (at most a few times a second).
export async function findTitle(item, anime = false, onSome = null) {
  const film = item.kind === "movie";
  const want = sameName(item.title);
  const described = new Map();
  const pick = (results) => {
    const hits = groupReleases(results.map((r) => {
      const k = r.hash || r.link;
      if (!described.has(k)) described.set(k, describe(r.title, r.via));
      return { r, d: described.get(k) };
    })).filter((g) => g.kind === item.kind && sameName(g.title) === want && (!film || !g.year || !item.year || Math.abs(g.year - item.year) <= 1))
      .sort((a, b) => b.count - a.count);
    if (!hits.length) return null;
    return summarise({ ...hits[0], versions: hits.flatMap((g) => g.versions) });
  };
  let last = 0, timer;
  const some = onSome && ((results) => {
    clearTimeout(timer);
    const run = () => { last = Date.now(); const g = pick(results); if (g) onSome(g); };
    if (Date.now() - last > 400) run(); else timer = setTimeout(run, 400);
  });
  const results = await findReleases(item.title, film ? "movie" : "tv", film && item.year ? [`${item.title} ${item.year}`] : [], anime || item.anime ? "anime" : "general", some);
  clearTimeout(timer);
  return pick(results);
}

// Genres to browse by. The film database numbers them differently for films and series, and some exist for only one
// (series have no Horror or Romance; their Action comes as "Action & Adventure").
export const GENRES = [
  { name: "Action", movie: 28, tv: 10759 }, { name: "Comedy", movie: 35, tv: 35 }, { name: "Drama", movie: 18, tv: 18 },
  { name: "Thriller", movie: 53, tv: null }, { name: "Horror", movie: 27, tv: null }, { name: "Romance", movie: 10749, tv: null },
  { name: "Sci-Fi", movie: 878, tv: 10765 }, { name: "Animation", movie: 16, tv: 16 }, { name: "Crime", movie: 80, tv: 80 },
  { name: "Mystery", movie: 9648, tv: 9648 }, { name: "Family", movie: 10751, tv: 10751 }, { name: "Fantasy", movie: 14, tv: 10765 },
  { name: "Documentary", movie: 99, tv: 99 }, { name: "Adventure", movie: 12, tv: 10759 }, { name: "War", movie: 10752, tv: 10768 },
  { name: "Western", movie: 37, tv: 37 },
];

// byGenres is what the film database has in all of the given genres, of one kind: the most popular, or the best rated.
// For anime, it's Japanese animation in those genres.
export function byGenres(kind, genres, best = false, anime = false) {
  const ids = [...new Set(genres.map((g) => g[kind]))];
  if (!ids.length || ids.some((id) => !id)) return Promise.resolve([]);
  if (anime) ids.push(16);
  const sort = best ? `vote_average.desc&vote_count.gte=${anime ? 150 : 400}` : "popularity.desc&vote_count.gte=30";
  return tmdbList(`discover/${kind}?with_genres=${[...new Set(ids)].join(",")}${anime ? ANIME : ""}&sort_by=${sort}&include_adult=false`, kind);
}

// Anime only: Japanese animation.
const ANIME = "&with_original_language=ja";
export const animeList = (kind, more = "") => tmdbList(`discover/${kind}?with_genres=16${ANIME}&include_adult=false${more}`, kind);

// ---- availability ----

// What can be downloaded for one film or series, found once and kept for the session: the search starts the moment
// a page asks (not when someone presses Get), the first answers come as the first sites reply, and the rest fill in.
// Then, for any film, season or episode, the one download to take at the quality chosen: nobody picks releases.


const found = new Map(); // title id -> { state, group, more, at }
const FRESH = 10 * 60 * 1000;

// availability(item) is reactive: state is "looking", "ready", "none" or "failed"; group grows while more is true.
export function availability(item, anime = false) {
  const k = item.id;
  const had = found.get(k);
  if (had && (had.state === "looking" || had.more || Date.now() - had.at < FRESH)) return had;
  const a = $state({ state: "looking", group: null, more: true, at: Date.now() });
  found.set(k, a);
  findTitle(item, anime, (g) => { a.group = g; a.state = "ready"; })
    .then((g) => { if (g) { a.group = g; a.state = "ready"; } else if (!a.group) a.state = "none"; })
    .catch(() => { if (!a.group) a.state = "failed"; })
    .finally(() => { a.more = false; a.at = Date.now(); });
  return a;
}

// A series' season, looked for on its own ("Show S08", "Show Season 8"): the show's name alone matches so much that
// each site's first hundred results hold only a few of any one season. Once per season; what's found joins the group.
export function lookSeason(a, item, season, anime = false) {
  if (!a || !(season > 0)) return;
  a.seasons ??= {};
  if (a.seasons[season]) return;
  a.seasons[season] = true;
  const plain = item.title.replace(/[:!?'’.,]/g, " ").replace(/\s+/g, " ").trim();
  const want = sameName(item.title);
  findReleases(`${plain} S${String(season).padStart(2, "0")}`, "tv", [`${plain} Season ${season}`], anime || item.anime ? "anime" : "general")
    .then((results) => {
      const mine = groupReleases(results.map((r) => ({ r, d: describe(r.title, r.via) }))).filter((g) => g.kind === "tv" && sameName(g.title) === want);
      const had = new Set((a.group?.versions || []).map((v) => v.r.hash || v.r.link));
      const fresh = mine.flatMap((g) => g.versions).filter((v) => !had.has(v.r.hash || v.r.link));
      if (!fresh.length) return;
      a.group = summarise({ ...(a.group || mine[0]), versions: [...(a.group?.versions || []), ...fresh] });
      a.state = "ready";
    })
    .catch(() => { a.seasons[season] = false; });
}

// The qualities people choose between, best first; "Other" (unstated) is never chosen on purpose.
export const QUALITIES = ["4K", "1080p", "720p"];
export const qualityName = (r) => ({ "4K": "4K", "1080p": "Full HD", "720p": "HD" })[r] || r;

// The download to take from a list at a quality: that quality's best; without one, the nearest below it, then above;
// with none stated at all, the best there is.
export function pickAt(list, res) {
  if (!list?.length) return null;
  const qs = qualitiesOf(list);
  // Within a quality, the best of a sensible size: not a 13 GB copy of one episode when most are 2 GB.
  const sane = (l) => {
    const sz = l.map((v) => v.r.size || 0).filter(Boolean).sort((a, b) => a - b);
    if (sz.length < 3) return l;
    const ok = l.filter((v) => !v.r.size || v.r.size <= sz[sz.length >> 1] * 2);
    return ok.length ? ok : l;
  };
  const at = (r) => { const l = qs.find((q) => q.res === r)?.list; return l?.length ? sane(l)[0] : undefined; };
  const i = QUALITIES.indexOf(res);
  const order = [...QUALITIES.slice(i), ...QUALITIES.slice(0, i).reverse()];
  for (const r of order) { const v = at(r); if (v) return v; }
  return at(suggestedQuality(qs)) || null;
}

// A series' releases, sorted into whole seasons and single episodes: season -> { packs, eps: episode -> releases }.
export function bySeason(group) {
  const m = new Map();
  for (const v of group?.versions || []) {
    const s = v.d.season;
    if (s == null) continue;
    if (!m.has(s)) m.set(s, { packs: [], eps: new Map() });
    const e = m.get(s);
    if (v.d.episode == null) { if (!v.d.absTo && !v.d.seasonPart) e.packs.push(v); }
    else e.eps.set(v.d.episode, [...(e.eps.get(v.d.episode) || []), v]);
  }
  return m;
}

// ---- castnow ----

// What's playing on a TV, in the Android app: the app follows the cast and tells the page; the page can pause it or
// open the remote. Nothing on the web (the iPad casts from its own player).

const app = appCan("castNow") ? bridge : null;
export const cast = $state({ now: null }); // { title, device, playing, poster } or null

if (app) {
  try { cast.now = JSON.parse(app.castNow()); } catch { cast.now = null; }
  fromApp("Cast", (state) => { cast.now = state; });
}
export const castToggle = () => app?.castToggle();
export const castOpen = () => app?.castOpen();

// ---- everywhere ----

// Conversions to play everywhere, as they stand on the NAS: what's converting (how far, paused or not), what's queued
// in order, and why nothing is moving when nothing is. Everyone sees the same, so nobody asks twice.

// helpers: devices (phones lent to the NAS, the Mac) converting films' pictures for older Chromecast devices, each
// { path, stage, done, paused, why, device }.
export const conv = $state({ now: null, helpers: [], queue: [], wait: "soon", temp: null, night: false, startAt: 48, pauseAt: 54 });

let timer = null;
let users = 0;
let last = 0;
// The pace of what's converting, from the last couple of minutes (a pause or a slow start doesn't skew it).
let samples = [];

function note() {
  const n = conv.now;
  if (!n || n.paused) return;
  const t = Date.now() / 1000;
  if (samples.length && samples[0].path !== n.path) samples = [];
  samples.push({ path: n.path, t, done: n.done || 0 });
  samples = samples.filter((s) => t - s.t <= 150);
}

// minutesLeft is how long it should take still, by the recent pace; 0 when it can't tell yet.
function minutesLeft(st) {
  const a = samples[0], b = samples.at(-1);
  if (a && b && b.t - a.t >= 20 && b.done > a.done) return Math.max(1, Math.round(((1 - st.done) * (b.t - a.t)) / (b.done - a.done) / 60));
  const spent = Date.now() / 1000 - (st.started || 0);
  return st.done > 0.05 && spent > 120 ? Math.max(1, Math.round((spent * (1 - st.done)) / st.done / 60)) : 0;
}

async function load() {
  clearTimeout(timer);
  last = Date.now();
  try {
    Object.assign(conv, { now: null, helpers: [], helperQueue: [], queue: [], wait: "soon", temp: null, night: false, startAt: 48, pauseAt: 54 }, await get("api/everywhere/status"));
    note();
  } catch {
    /* tried again shortly */
  }
  if (users) timer = setTimeout(load, conv.now || conv.helpers?.length || conv.queue.length ? 4000 : 30000);
}

// watchConversions keeps the status fresh while a page shows it; the function it gives back stops that.
export function watchConversions() {
  // A page coming into view asks afresh, unless it was asked a moment ago.
  if (++users === 1 || Date.now() - last > 3000) load();
  return () => {
    if (--users === 0) clearTimeout(timer);
  };
}

// refreshConversions asks again now, as after asking for one.
export const refreshConversions = () => load();

// The same film whichever Vault asks: by its path, or its file name (a person's library may sit elsewhere).
const base = (p) => p.slice(p.lastIndexOf("/") + 1);
const same = (a, b) => a === b || base(a) === base(b);

// convOf is where a video stands: { kind: "now", done, paused, started } or { kind: "queued", pos (0 = next), how
// ("waiting" asked for by hand, "auto" nightly) }, or null.
export function convOf(path) {
  if (!path) return null;
  const h = (conv.helpers || []).find((x) => same(x.path, path));
  if (h) return { kind: "now", on: "helper", ...h };
  if (conv.now && same(conv.now.path, path)) return { kind: "now", ...conv.now };
  const i = conv.queue.findIndex((q) => same(q.path, path));
  if (i >= 0) return { kind: "queued", pos: i, how: conv.queue[i].how };
  // Waiting for a phone (or the Mac) to make its picture again, for older Chromecast devices.
  const k = (conv.helperQueue || []).findIndex((q) => same(q, path));
  return k < 0 ? null : { kind: "queued", pos: k, how: "helper" };
}

// deviceName keeps a device's name short enough for a line.
const deviceName = (d) => (!d ? "a phone" : d.length > 16 ? d.slice(0, 15) + "…" : d);

// convLine says it in a few words: "42% · 6 min left", "Queued · drive 51°, starts at 48°", "Queued · tonight".
export function convLine(st) {
  if (!st) return "";
  // On a phone (or the Mac), for older Chromecast devices: what it's doing, or why it's waiting; then the NAS
  // adding the sound.
  if (st.on === "helper") {
    const pct = Math.floor((st.done || 0) * 100);
    const on = `On ${deviceName(st.device)}`;
    if (st.stage === "finishing") return `Finishing · ${pct}%`;
    if (st.paused) return `${on} · waiting${st.why ? `, ${st.why}` : ""}`;
    return { downloading: `${on} · fetching ${pct}%`, uploading: `${on} · sending ${pct}%` }[st.stage] || `${on} · converting ${pct}%`;
  }
  if (st.kind === "now") {
    if (st.paused) return { hot: `Paused · drive ${conv.temp}°, resumes at ${conv.startAt}°`, watching: "Paused · someone's watching", previews: "Paused · making previews", disk: "Paused · drive in use" }[st.why] || "Paused · NAS busy";
    const pct = Math.floor((st.done || 0) * 100);
    const left = minutesLeft(st);
    return `Converting · ${pct}%${left ? ` · ${left} min left` : ""}`;
  }
  if (st.how === "helper") return st.pos > 0 ? `Queued · for a phone, ${st.pos} ahead` : "Queued · for a phone";
  if (st.how === "auto" && !conv.night) return "Queued · tonight";
  if (conv.wait === "hot") return `Queued · drive ${conv.temp}°, starts at ${conv.startAt}°`;
  if (st.pos > 0 || conv.now) return `Queued · ${st.pos + (conv.now ? 1 : 0)} ahead`;
  if (conv.wait === "busy") return "Queued · someone's watching";
  return "Queued · starting";
}

// ---- genres ----

// The genres picked in Discover, and whether their picker is open: shared by Media's header, where the button is,
// and Discover, which shows the picker and what's in those genres. They carry on for this visit.
export const genres = $state({ picked: [], open: false });

// What Media shows: everything ("all"), films, series, or anime only. It carries between Discover, Library and Search
// for this visit.
export const view = $state({ filter: "all" });

// ---- mylist ----

// My List: films and series to watch later, kept on the NAS for each person, on every device.

export const myList = $state({ items: null });
let asked = false;

export function loadMyList() {
  if (asked) return;
  asked = true;
  get("api/mylist").then((d) => (myList.items = d.items || [])).catch(() => (myList.items = []));
}

export const onMyList = (id) => !!id && (myList.items || []).some((x) => x.id === id);

// Adds a title (from the film database: id "movie:603") or takes it off, at once on screen.
export async function toggleMyList(x) {
  if (!x?.id) return;
  const on = !onMyList(x.id);
  const before = myList.items;
  myList.items = on ? [{ id: x.id, kind: x.kind, title: x.title, year: x.year || "", poster: x.poster || "" }, ...(before || [])] : (before || []).filter((y) => y.id !== x.id);
  try {
    const d = await post("api/mylist", { id: x.id, kind: x.kind, title: x.title, year: String(x.year || ""), poster: x.poster || "", on });
    myList.items = d.items;
    toast(on ? "Added to My List" : "Removed from My List");
  } catch (err) {
    myList.items = before;
    failed(err);
  }
}

// ---- tvcast ----

// Play on TV, from a phone: while V-alt is open on a TV, it asks every few seconds whether something was sent to it,
// takes it, and plays it in the app's player as the NAS says: the film, from where the phone was, with its subtitles.



async function take() {
  try {
    const { cast } = await get("api/cast");
    if (!cast) return;
    await post("api/cast/taken", { id: cast.id });
    const name = cast.path.split("/").pop();
    dimForFilm();
    playInApp({ path: cast.path, name, title: name.replace(/\.[^.]+$/, ""), subtitle: cast.subtitle || "", start: typeof cast.resume === "number" ? cast.resume : undefined });
  } catch { /* asked again in a moment */ }
}

export function watchForCasts() {
  every(3000, take);
}

// ---- tv ----

// Play on TV: the TV's Home screen asks the NAS every few seconds for anything to play, and plays it in its own VLC,
// straight from the NAS. This leaves the request (the film or episode, where it was, which subtitles), and says
// whether the TV has taken it.

let tvKnown = null;
let tvKnownAt = 0;
// tvSeen: how long ago the TV last asked, in seconds; -1 if there's no TV.
export async function tvSeen() {
  if (tvKnown !== null && Date.now() - tvKnownAt < 20000) return tvKnown;
  try {
    tvKnown = (await get("api/cast/status")).tvSeen ?? -1;
  } catch {
    tvKnown = -1;
  }
  tvKnownAt = Date.now();
  return tvKnown;
}

// sendToTV says "playing" once the TV has it, or "waiting" if it hasn't taken it within ten seconds (it isn't at
// Home): it starts when it gets there, within two minutes.
export async function sendToTV({ path, resume = null, subtitle = null }) {
  const { id } = await post("api/cast", { path, ...(resume != null ? { resume } : {}), ...(subtitle != null ? { subtitle } : {}) });
  try {
    return await poll(async () => ((await get(`api/cast/status?id=${encodeURIComponent(id)}`)).taken ? "playing" : null), { every: 1000, within: 10_000 });
  } catch (err) {
    if (err?.timeout) return "waiting";
    throw err;
  }
}

// ---- spatial ----

// V-alt on a TV, driven by a remote: the arrows move to the nearest thing that can be pressed in that direction, OK
// presses it, and Back (from the app) closes whatever is open on top first. While a sheet or menu is open, the arrows
// stay inside it. Only on a TV; phones and computers are untouched.

const FOCUSABLE = 'a[href], button:not([disabled]), input:not([disabled]), select, textarea, [tabindex]:not([tabindex="-1"]), [role="button"], [role="tab"], [role="radio"], [role="switch"], [role="slider"]';
// Anything open on top of the page: a sheet or menu, a dialog, a title's page, the viewer.
const LAYERS = ".scrim, .dl-scrim, .viewer, [role=\"dialog\"], [role=\"alertdialog\"]";

// The top layer open (a sheet, a menu, a viewer), or the page.
function scope() {
  const open = [...document.querySelectorAll(LAYERS)].filter(visible);
  return open.at(-1) || document.body;
}

function visible(el) {
  const r = el.getBoundingClientRect();
  if (!r.width || !r.height) return false;
  const st = getComputedStyle(el);
  return st.visibility !== "hidden" && st.display !== "none" && +st.opacity !== 0;
}

// What the remote can land on: shown, able to take focus (a label marked as a button but not focusable isn't), and
// not the TV's own menu or Media screens, which take the remote themselves.
function candidates() {
  return [...scope().querySelectorAll(FOCUSABLE)].filter((el) => el.tabIndex >= 0 && visible(el) && !el.closest("[inert], [aria-hidden='true'], .tv-bar, .tv-app"));
}

// The nearest in a direction: straight ahead counts most; off to the side counts against it.
function nearest(from, dir) {
  const a = from.getBoundingClientRect();
  const ax = a.left + a.width / 2, ay = a.top + a.height / 2;
  let best = null, bestScore = Infinity;
  for (const el of candidates()) {
    if (el === from || el.contains(from) || from.contains(el)) continue;
    const b = el.getBoundingClientRect();
    const bx = b.left + b.width / 2, by = b.top + b.height / 2;
    let along, across;
    if (dir === "ArrowRight") { along = b.left - a.right; across = by - ay; if (bx <= ax + 1) continue; }
    else if (dir === "ArrowLeft") { along = a.left - b.right; across = by - ay; if (bx >= ax - 1) continue; }
    else if (dir === "ArrowDown") { along = b.top - a.bottom; across = bx - ax; if (by <= ay + 1) continue; }
    else { along = a.top - b.bottom; across = bx - ax; if (by >= ay - 1) continue; }
    const score = Math.max(0, along) + Math.abs(across) * 2.5;
    if (score < bestScore) { bestScore = score; best = el; }
  }
  return best;
}

function focusOn(el) {
  el.focus({ preventScroll: true });
  el.scrollIntoView({ block: "nearest", inline: "nearest", behavior: "smooth" });
}

// Where to start when nothing is focused yet: the first thing in the open layer, or in the page's main part.
function first() {
  const c = candidates();
  // A page's main action (Play, Get, Done) where it has one; otherwise its first thing that isn't the tab bar.
  return c.find((el) => el.matches(".media-play, .lib-play, .nf-primary, .pill.primary")) || c.find((el) => !el.closest(".nav") && !el.matches(".tp-back")) || c[0];
}

// With the TV's frame (a rail and Media beside V-alt's pages), the arrows here are only the pages'.
const pageHasRemote = () => !document.documentElement.classList.contains("tv-shell") || document.documentElement.dataset.tvFocus === "page";

function onKey(ev) {
  if (!pageHasRemote()) return;
  const k = ev.key;
  const t = document.activeElement;
  const typing = t && (t.tagName === "TEXTAREA" || (t.tagName === "INPUT" && !["checkbox", "radio", "range", "button"].includes(t.type)));
  if (k.startsWith("Arrow")) {
    // In a text box, left and right move the cursor; up and down leave it.
    if (typing && (k === "ArrowLeft" || k === "ArrowRight")) return;
    // A slider takes left and right itself.
    if (t?.getAttribute?.("role") === "slider" || t?.type === "range") { if (k === "ArrowLeft" || k === "ArrowRight") return; }
    ev.preventDefault();
    const inScope = t && t !== document.body && scope().contains(t);
    const next = inScope ? nearest(t, k) : first();
    if (next) focusOn(next);
    // Nothing further up in a page (not a sheet): the menu at the top.
    else if (k === "ArrowUp" && scope() === document.body) window.dispatchEvent(new Event("tv-up-edge"));
  } else if ((k === "Enter" || k === " ") && !typing) {
    // OK presses what the remote is on, whatever it is (a remote's OK isn't always a keyboard's Enter to a button).
    if (!t || t === document.body || !scope().contains(t)) { const f = first(); if (f) focusOn(f); ev.preventDefault(); return; }
    if (t.tagName === "SELECT" || (t.tagName === "INPUT" && ["checkbox", "radio"].includes(t.type) && k === " ")) return;
    ev.preventDefault();
    if (!ev.repeat) t.click();
  }
}

// Back from the app: a sheet or menu open on top closes first (as a tap outside it would); says whether it did.
fromApp("Back", () => {
  const open = [...document.querySelectorAll(".scrim, .dl-scrim")].filter(visible).at(-1);
  if (!open) return false;
  open.dispatchEvent(new MouseEvent("click", { bubbles: true }));
  return true;
});

export function startTV() {
  document.documentElement.classList.add("tv");
  // The ring shows from the start: where the remote is, before the first press.
  setTimeout(() => { if (!pageHasRemote()) return; const f = first(); if (f && (document.activeElement === document.body || !document.activeElement)) focusOn(f); }, 1200);
  window.addEventListener("keydown", onKey, true);
  // Something new on screen (a page, a sheet): the remote starts there, not lost behind it.
  // Into a page from the rail: its first thing.
  window.addEventListener("tv-enter-page", () => { const f = first(); if (f) focusOn(f); });
  new MutationObserver(() => {
    if (!pageHasRemote()) return;
    const t = document.activeElement;
    if (!t || t === document.body || !scope().contains(t) || !visible(t)) {
      const f = first();
      if (f) f.focus({ preventScroll: true });
    }
  }).observe(document.body, { childList: true, subtree: true });
}

// ---- media ----

// The film library: the Movies and TV Shows folders as titles (films, and series with their episodes), dressed with
// posters, descriptions and ratings from the film database. The TV reads the same list from the NAS.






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
