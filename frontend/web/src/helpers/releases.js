// Choosing a download, the same on the phone and the TV: the releases of one film, season or episode, grouped by
// picture quality (what each costs in size, whether any plays everywhere or on an older Chromecast), the best of
// each quality first, and the words both screens show for them.
import { RES_ORDER, castRank } from "./titles.js";
import { bytes } from "./size.js";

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
