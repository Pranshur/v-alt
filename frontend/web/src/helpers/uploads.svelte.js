// Uploads go in 4 MB pieces. A dropped connection, a locked phone or a NAS restart only costs the piece in flight:
// it waits, retries, and carries on from what the NAS already has. Picking the same file again also resumes.
import { bytes, post, toast } from "./data.svelte.js";

const CHUNK = 4 << 20;
export const uploads = $state({ active: false, paused: false, waiting: false, name: "", meta: "", progress: 0, version: 0, index: 0, count: 0 });

const queue = [];
let running = false;
let current = null;
let stopping = false;
let wakeUp = null;

const wake = () => { const fn = wakeUp; wakeUp = null; fn?.(); };
const pause = (ms) => new Promise((resolve) => { wakeUp = resolve; setTimeout(() => { if (wakeUp === resolve) wake(); }, ms); });
window.addEventListener("online", wake);

export function addUploads(files, path, rels = []) {
  // A single file's name is just a name: a slash in it (Google Drive allows them) isn't a folder.
  files.forEach((file, i) => queue.push({ file, path, rel: rels[i] || file.webkitRelativePath || file.name.replace(/[\\/]/g, "-") }));
  uploads.count += files.length;
  if (!running && queue.length) run();
}

export function togglePause() {
  uploads.paused = !uploads.paused;
  if (uploads.paused) current?.abort(); else wake();
}

export function stopUploads() {
  stopping = true;
  queue.length = 0;
  current?.abort();
  wake();
}

function send(id, offset, blob, onProgress) {
  return new Promise((resolve) => {
    const x = new XMLHttpRequest();
    current = x;
    x.open("PUT", `api/upload/chunk?id=${id}&offset=${offset}`);
    x.setRequestHeader("X-Vault", "1");
    x.setRequestHeader("Content-Type", "application/octet-stream");
    x.upload.onprogress = (ev) => onProgress(ev.loaded);
    x.onload = () => { let body = {}; try { body = JSON.parse(x.responseText); } catch { /* no details */ } resolve({ status: x.status, body }); };
    x.onerror = () => resolve({ status: 0, body: {} });
    x.onabort = () => resolve({ status: -1, body: {} });
    x.timeout = 120000;
    x.ontimeout = () => resolve({ status: 0, body: {} });
    x.send(blob);
  });
}

async function withRetry(fn) {
  for (let fails = 0; ; fails++) {
    try { return await fn(); } catch (err) {
      // A full space (507) is an answer, not the NAS out of reach: said at once, not retried.
      if (stopping || (!err.unreachable && (err.status < 500 || err.status === 507))) throw err;
      uploads.waiting = true;
      uploads.meta = navigator.onLine ? "Can't reach the NAS · retrying" : "Waiting for a connection";
      await pause(Math.min(30000, 1000 * 2 ** Math.min(fails, 5)));
    }
  }
}

async function one(job) {
  const key = [job.path, job.rel, job.file.size, job.file.lastModified].join("|");
  const size = job.file.size;
  const started = await withRetry(() => post("api/upload/start", { path: job.path, rel: job.rel, size, key }));
  const { id } = started;
  let offset = started.received;
  const t0 = performance.now(), from = offset;
  const show = (at) => {
    const secs = (performance.now() - t0) / 1000;
    const rate = secs > 1 ? ` · ${bytes((at - from) / secs)}/s` : "";
    uploads.meta = `${bytes(at)} of ${bytes(size)}${rate}`;
    uploads.progress = size ? at / size : 1;
  };
  if (offset > 0) show(offset);
  for (let fails = 0; offset < size; ) {
    if (stopping) { post("api/upload/cancel", { id }).catch(() => {}); throw new Error("Upload stopped."); }
    if (uploads.paused) { uploads.meta = "Paused"; await pause(3600000); continue; }
    const end = Math.min(offset + CHUNK, size);
    const r = await send(id, offset, job.file.slice(offset, end), (loaded) => show(offset + loaded));
    if (r.status === 200 || r.status === 409) {
      offset = typeof r.body.received === "number" ? r.body.received : end;
      fails = 0;
      uploads.waiting = false;
      show(offset);
      continue;
    }
    if (r.status === -1) continue;
    if ((r.status >= 400 && r.status < 500 && r.status !== 408 && r.status !== 429) || r.status === 507) throw new Error(r.body.error || "The upload failed.");
    fails++;
    uploads.waiting = true;
    uploads.meta = navigator.onLine ? "Connection lost · retrying" : "Waiting for a connection";
    await pause(Math.min(30000, 1000 * 2 ** Math.min(fails, 5)));
  }
  return withRetry(() => post("api/upload/finish", { id }));
}

// A phone that dims mid-upload would pause the page, so the screen is kept on while files are going up.
let lock = null;
async function holdScreen(on) {
  try {
    if (on && !lock && document.visibilityState === "visible") lock = await navigator.wakeLock?.request("screen");
    if (!on) { await lock?.release(); lock = null; }
  } catch { /* the phone may simply sleep */ }
}
document.addEventListener("visibilitychange", () => { if (running && document.visibilityState === "visible") { lock = null; holdScreen(true); } });

async function run() {
  running = true;
  stopping = false;
  uploads.active = true;
  uploads.index = 0;
  holdScreen(true);
  let done = 0, failures = 0;
  while (queue.length) {
    const job = queue.shift();
    uploads.index++;
    uploads.name = job.rel;
    uploads.meta = "Starting";
    uploads.progress = 0;
    try { await one(job); done++; } catch (err) { failures++; if (!stopping) toast(`${job.file.name}: ${err.message}`); }
    uploads.version++;
  }
  holdScreen(false);
  uploads.active = false;
  uploads.paused = false;
  uploads.waiting = false;
  uploads.count = 0;
  running = false;
  if (done) toast(`${done} ${done === 1 ? "file" : "files"} uploaded${failures ? `, ${failures} failed` : ""}`);
}

// Folders dropped from a computer arrive as entries, read here with their paths kept.
export async function filesFromDrop(dt) {
  const files = [], rels = [];
  const entries = [...(dt?.items || [])].map((i) => i.webkitGetAsEntry?.()).filter(Boolean);
  if (!entries.length) {
    for (const f of dt?.files || []) { files.push(f); rels.push(f.name); }
    return { files, rels };
  }
  const readAll = (reader) => new Promise((resolve) => {
    const out = [];
    const next = () => reader.readEntries((batch) => { if (!batch.length) resolve(out); else { out.push(...batch); next(); } }, () => resolve(out));
    next();
  });
  async function walk(entry, prefix) {
    if (entry.isFile) {
      const file = await new Promise((resolve) => entry.file(resolve, () => resolve(null)));
      if (file) { files.push(file); rels.push(prefix + entry.name); }
    } else if (entry.isDirectory && !entry.name.startsWith(".")) {
      for (const child of await readAll(entry.createReader())) await walk(child, prefix + entry.name + "/");
    }
  }
  for (const e of entries) await walk(e, "");
  return { files, rels };
}
