// Play on TV: the TV's Home screen asks the NAS every few seconds for anything to play, and plays it in its own VLC,
// straight from the NAS. This leaves the request (the film or episode, where it was, which subtitles), and says
// whether the TV has taken it.
import { get, poll, post } from "./data.svelte.js";

let known = null;
let knownAt = 0;
// tvSeen: how long ago the TV last asked, in seconds; -1 if there's no TV.
export async function tvSeen() {
  if (known !== null && Date.now() - knownAt < 20000) return known;
  try {
    known = (await get("api/cast/status")).tvSeen ?? -1;
  } catch {
    known = -1;
  }
  knownAt = Date.now();
  return known;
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
