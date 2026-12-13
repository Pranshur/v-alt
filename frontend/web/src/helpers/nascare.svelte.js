// The NAS as the NAS pages show it: the health check's last reading (with whether V-alt has the drive), the network
// drives and the backup, and looking after it (self-tests, updates, power). One copy, shared by the NAS page and the
// Backup page, so each shows what the other just did.
import { get, load } from "./data.svelte.js";

export const nasCare = $state({
  data: null, // api/health: { health, storage, downloads, seen, now }
  error: null, // why the first reading couldn't be had
  net: null, // api/netdrives: { drives, backup, suggest }
  care: null, // api/care: self-tests, updates, power
  autoUpdates: true,
  schedule: null, // the backup's
  updateSchedule: null, // when updates run: { day (0 Sunday … 6, -1 every day), at, min, next }
  refreshing: false, // a fresh health check asked for, not in yet
});

// refreshHealth reads the health check's last reading.
export async function refreshHealth() {
  try {
    await load("api/health", (d) => { nasCare.data = d; nasCare.error = null; });
  } catch (err) { if (!nasCare.data) nasCare.error = err; }
}

// loadCare reads the network drives and the looking after.
export async function loadCare() {
  try { nasCare.net = await get("api/netdrives"); } catch {}
  try {
    const c = await get("api/care");
    nasCare.care = c.care;
    nasCare.autoUpdates = c.autoUpdates;
    nasCare.schedule = c.schedule;
    nasCare.updateSchedule = c.updateSchedule;
  } catch {}
}

// checkNow asks for a new health check and waits (up to 30 seconds) for its reading.
export async function checkNow(post) {
  nasCare.refreshing = true;
  try {
    const before = nasCare.data?.health?.collectedAt;
    await post("api/health/refresh");
    // A check takes a few seconds; the page shows it as soon as it's in.
    for (let n = 0; n < 30; n++) {
      await new Promise((r) => setTimeout(r, 1000));
      await refreshHealth();
      if (nasCare.data?.health?.collectedAt !== before) break;
    }
  } finally { nasCare.refreshing = false; }
}
