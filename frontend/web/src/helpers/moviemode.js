// Movie mode, on a TV: when a film or episode starts, the lights that are on dim right down; back from the player,
// they come back as they were. Chosen on the TV (House), and kept on that TV only. What was dimmed is noted for the
// visit, so a reload while something plays still brings the lights back.
import { get, post } from "./data.svelte.js";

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
