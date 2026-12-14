// What can be downloaded for one film or series, found once and kept for the session: the search starts the moment
// a page asks (not when someone presses Get), the first answers come as the first sites reply, and the rest fill in.
// Then, for any film, season or episode, the one download to take at the quality chosen: nobody picks releases.
import { findTitle } from "./discover.js";
import { qualitiesOf, suggestedQuality } from "./releases.js";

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
