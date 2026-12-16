// Your choices apply everywhere and survive closing the app.
const KEY = "vault-prefs";
let saved = {};
try { saved = JSON.parse(localStorage.getItem(KEY) || "{}"); } catch { /* defaults below */ }

export const prefs = $state({ view: saved.view ?? null, sort: saved.sort ?? "name", desc: saved.desc ?? false, photosBy: saved.photosBy ?? "albums", // Albums first (a new name, so the old Timeline default isn't kept)
  // Subtitles in the player: their size (s, m, l) and colour (white or yellow).
  subSize: saved.subSize ?? "m", subColor: saved.subColor ?? "white" });

export function setPref(name, value) {
  prefs[name] = value;
  try { localStorage.setItem(KEY, JSON.stringify(prefs)); } catch { /* remembered until the app closes */ }
}

export function sorted(entries) {
  const { sort, desc } = prefs;
  const dir = desc ? -1 : 1;
  const name = (a, b) => a.name.localeCompare(b.name, undefined, { numeric: true, sensitivity: "base" });
  return [...entries].sort((a, b) => {
    if (a.dir !== b.dir) return a.dir ? -1 : 1;
    let c = 0;
    if (sort === "date") c = a.mtime - b.mtime;
    else if (sort === "size") c = a.size - b.size;
    return (c || name(a, b)) * dir;
  });
}
