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
