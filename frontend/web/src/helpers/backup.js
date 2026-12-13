// Bringing something back from the backup: the NAS copies it back, and V-alt waits, showing how far it's got.
import { get, poll, post } from "./data.svelte.js";

// restore({ path, version }) resolves with where it was put back ({ dest }) once the copy is done, and throws the
// NAS's reason if it couldn't. A big folder can take a while; after an hour it stops waiting (the NAS carries on).
export async function restore(what, { onProgress = () => {}, signal } = {}) {
  const { id, dest } = await post("api/backup/restore", what, { signal });
  try {
    return await poll(async (s) => {
      const st = await get(`api/backup/restore?id=${id}`, { signal: s });
      if (st.total) onProgress(st.done / st.total);
      if (st.state === "failed") throw new Error(st.error || "The restore didn't work.");
      if (st.state === "done") return { dest };
    }, { every: 600, within: 60 * 60_000, signal });
  } catch (err) {
    if (err?.timeout) throw new Error("The restore is still going. It carries on on the NAS; look again later.");
    throw err;
  }
}
