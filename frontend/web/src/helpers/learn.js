// Learning a remote's button: the Broadlink listens, and V-alt waits for it to hear a press.
import { get, poll, post } from "./data.svelte.js";

// Starts the Broadlink listening, then waits while still() holds. Gives { state: "heard" | "timeout" | "failed" |
// "left", error }: "left" when still() stopped holding (the sheet moved on), "timeout" when nothing was pressed.
export async function hearPress(remote, still, { every = 700, signal } = {}) {
  await post("api/home/learn", { remote }, { signal });
  try {
    return await poll(async (s) => {
      if (!still()) return { state: "left" };
      const st = await get("api/home/learn", { signal: s });
      return ["heard", "timeout", "failed"].includes(st.state) ? st : undefined;
    }, { every, within: 40_000, signal });
  } catch (err) {
    if (err?.timeout) return { state: "timeout" };
    throw err;
  }
}
