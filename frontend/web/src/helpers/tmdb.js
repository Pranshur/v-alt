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
  return (keyAsking ??= import("./data.svelte.js").then(({ get }) => get("api/suggest-key"))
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
