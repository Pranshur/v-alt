// Discover: what's trending and popular in the film database, and what's like what's already on the NAS. Lists are
// fetched once a visit; nothing here is stored or sent to the NAS.
import { get } from "./data.svelte.js";
import { image as img, tmdb } from "./tmdb.js";
import { describe, groupReleases, isAnime, norm } from "./titles.js";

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
        rating: x.vote_average || 0, overview: x.overview || "", anime: isAnime(x),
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
          rating: x.vote_average || 0, overview: x.overview || "", anime: isAnime(x),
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

// findTitle runs the usual search for one film or series someone searched for, and keeps the releases that are it:
// the same name (and a film's year), the most shared group of them. null when there are none yet.
// onSome, if given, hears the best group so far as sites answer (at most a few times a second).
export async function findTitle(item, anime = false, onSome = null) {
  const film = item.kind === "movie";
  const want = norm(item.title);
  const described = new Map();
  const pick = (results) => groupReleases(results.map((r) => {
    const k = r.hash || r.link;
    if (!described.has(k)) described.set(k, describe(r.title, r.via));
    return { r, d: described.get(k) };
  })).filter((g) => g.kind === item.kind && norm(g.title) === want && (!film || !g.year || !item.year || g.year === item.year))
    .sort((a, b) => b.count - a.count)[0] || null;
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
