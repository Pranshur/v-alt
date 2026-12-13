// Play on TV, from a phone: while V-alt is open on a TV, it asks every few seconds whether something was sent to it,
// takes it, and plays it in the app's player as the NAS says: the film, from where the phone was, with its subtitles.
import { playInApp } from "./app.js";
import { dimForFilm } from "./moviemode.js";
import { every, get, post } from "./data.svelte.js";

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
