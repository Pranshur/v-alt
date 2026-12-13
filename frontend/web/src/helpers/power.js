// Turning the NAS off or letting go of its drive, safely, and mounting an ejected drive again: what's asked of the
// NAS, and how to tell when it's done. The NAS page shows the stages; this decides them. `net` is the NAS client
// ({ ask, post, get, poll }, see api.js and netdrives.js), `signal` ends the wait when the page closes.

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// powerDown turns the NAS off ("off") or ejects its drive ("eject"). It resolves to { stage: "done" } or
// { stage: "failed", error }, or to null if the page closed (signal) or the person moved on (still() false).
export async function powerDown(kind, net, { signal, still = () => true, settle = 15000 } = {}) {
  try {
    // Turning off: the NAS is gone before it could say it's done, so only the asking is waited for; whether it went
    // is seen below. Ejecting: its answer says whether it worked.
    if (kind === "off") await net.post("api/netdrives", { action: "care", job: "poweroff" });
    else {
      const res = await net.ask({ action: "care", job: "eject" });
      if (!res.ok) return { stage: "failed", error: res.error };
    }
  } catch (err) { return { stage: "failed", error: err.message }; }
  // Turning off: done once the NAS stops answering, and a little after, for the Pi to finish shutting down.
  // A check to a Pi that has just switched off can hang rather than fail, so each gives up after 5 seconds.
  // Ejecting: V-alt restarts without the drive; done once it says ejected.
  let gone = 0;
  try {
    const end = await net.poll(async (s) => {
      if (!still()) return "left";
      let c;
      try {
        c = await net.get("api/care", { timeout: 5000, signal: s });
      } catch (err) {
        if (err?.name === "AbortError") throw err;
        if (kind === "off" && ++gone >= 3) return "gone";
        return;
      }
      gone = 0;
      const p = c.care?.power || {};
      if (p.state === "failed") return { error: p.error };
      if (kind === "eject" && p.state === "ejected") return "ejected";
    }, { every: 2000, within: 180_000, signal });
    if (end === "left") return null;
    if (end === "gone") {
      await sleep(settle);
      return still() ? { stage: "done" } : null;
    }
    if (end === "ejected") return { stage: "done" };
    return { stage: "failed", error: end.error };
  } catch (err) {
    if (err?.name === "AbortError") return null;
    return still() ? { stage: "failed", error: "The NAS didn't answer. Wait a minute before unplugging anything, then check the drive's light has stopped." } : null;
  }
}

// mountDrive brings back an ejected drive that's still plugged in. It resolves to { back: true }, { error }, or
// { slow: true } when it's taking long (the NAS carries on), or null if the page closed.
export async function mountDrive(net, { signal } = {}) {
  const res = await net.ask({ action: "care", job: "mount" });
  if (!res.ok) return { error: res.error };
  try {
    return await net.poll(async (s) => {
      const c = await net.get("api/care", { timeout: 5000, signal: s }).catch((err) => { if (err?.name === "AbortError") throw err; return null; });
      if (!c) return; // V-alt restarting with the drive
      const p = c.care?.power || {};
      if (p.state === "ejected") return { error: p.error || "The drive couldn't be mounted." };
      if (!p.state && (await net.get("api/health", { signal: s }).catch(() => null))?.storage) return { back: true };
    }, { every: 2000, within: 80_000, signal });
  } catch (err) {
    if (err?.name === "AbortError") return null;
    if (err?.timeout) return { slow: true };
    throw err;
  }
}
