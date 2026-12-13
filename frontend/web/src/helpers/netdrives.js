import { get, poll, post } from "./data.svelte.js";

// askNetDrives hands one request to the NAS and waits for what came of it: { ok, error, shares, drive }. The NAS's
// own jobs (mounting, backing up) can take a couple of minutes; after that it says so rather than waiting on.
export async function askNetDrives(body, signal) {
  const { request } = await post("api/netdrives", body, { signal });
  try {
    return await poll(async (s) => (await get(`api/netdrives?request=${request}`, { signal: s, timeout: 5000 })).result,
      { every: 1000, within: 150_000, signal });
  } catch (err) {
    if (err?.name === "AbortError") throw err;
    return { ok: false, error: err?.timeout ? "The NAS didn't answer in time. Try again in a minute." : err?.message || "Something went wrong." };
  }
}
