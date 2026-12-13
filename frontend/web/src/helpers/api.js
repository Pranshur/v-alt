// Talking to V-alt. Every call to its own api/… goes through here, so each one has a time limit, can be cancelled,
// turns failures into one kind of error, and tells the app when the NAS seems gone (whenLost), which then reconnects
// by itself. poll() waits for a job on the NAS; every() repeats a refresh. Both pause while V-alt is in the background.
// Raw fetch is left only for what isn't V-alt's API: outside sites, the app's own page, and plain file contents.

export const TIMEOUT = 15_000;

export class ApiError extends Error {
  // data: V-alt's whole answer, when it said no with more than a reason.
  constructor(message, { offline = false, status = 0, unreachable = false, timeout = false, data = null } = {}) {
    super(message);
    Object.assign(this, { offline, status, unreachable, timeout, data });
  }
  // The NAS couldn't be asked (gone, restarting, too slow), as opposed to it answering "no".
  get away() {
    return this.unreachable || this.timeout || this.offline || (this.status >= 502 && this.status <= 504);
  }
}

let onLost = () => {};
export const whenLost = (fn) => { onLost = fn; };

// The network, swappable so tests can stand in for the NAS.
let net = (url, init) => fetch(url, init);
export const useNetwork = (fn) => { net = fn; };

const hidden = () => typeof document !== "undefined" && document.hidden;

// The caller's signal and a time limit, as one signal.
function limit(signal, ms) {
  const c = new AbortController();
  const stop = () => c.abort(signal.reason);
  if (signal?.aborted) stop();
  signal?.addEventListener("abort", stop, { once: true });
  const timer = ms ? setTimeout(() => c.abort(new DOMException("The NAS is taking too long.", "TimeoutError")), ms) : 0;
  return {
    signal: c.signal,
    clear() { clearTimeout(timer); },
    done() { clearTimeout(timer); signal?.removeEventListener("abort", stop); },
  };
}

// opts: headers (added to V-alt's own), signal (cancels), timeout (ms until V-alt starts answering; 0 for none),
// stream (gives back the answer's Response once it has started, for answers read as they arrive; the signal still
// cancels it), keepalive (finishes even as the page goes away).
async function call(url, init, { headers, signal, timeout = TIMEOUT, stream = false, keepalive = false } = {}) {
  const lim = limit(signal, timeout);
  let streaming = false;
  try {
    let res;
    try {
      res = await net(url, { ...init, headers: { ...init.headers, ...headers }, signal: lim.signal, keepalive });
    } catch (err) {
      throw failure(err, signal, lim.signal);
    }
    // 502–504: Tailscale reached the NAS but V-alt wasn't answering (restarting, or waiting for its drive).
    if (res.status >= 502 && res.status <= 504) onLost();
    if (stream && res.ok) { lim.clear(); streaming = true; return res; }
    let data;
    try {
      data = await res.json().catch((err) => { if (lim.signal.aborted) throw err; return {}; });
    } catch (err) {
      throw failure(err, signal, lim.signal);
    }
    if (data?.offline) onLost();
    if (!res.ok) throw new ApiError(data?.error || "Something went wrong.", { offline: !!data?.offline, status: res.status, data });
    return data;
  } finally {
    if (!streaming) lim.done();
  }
}

function failure(err, mine, limited) {
  if (mine?.aborted) return err;
  onLost();
  if (limited.aborted) return new ApiError("The NAS is taking too long.", { timeout: true });
  return new ApiError("Can't reach the NAS. Is Tailscale on?", { unreachable: true });
}

export const get = (url, opts) => call(url, { cache: "no-store", headers: {} }, opts);

export const post = (url, body, opts) =>
  call(url, { method: "POST", headers: { "Content-Type": "application/json", "X-Vault": "1" }, body: JSON.stringify(body ?? {}) }, opts);

const sleep = (ms, signal) => new Promise((resolve, reject) => {
  if (signal?.aborted) return reject(signal.reason);
  const t = setTimeout(() => { signal?.removeEventListener("abort", stop); resolve(); }, ms);
  const stop = () => { clearTimeout(t); reject(signal.reason); };
  signal?.addEventListener("abort", stop, { once: true });
});

// Waits for a job on the NAS: asks step(signal) every `every` ms until it returns something other than
// undefined/null/false, and returns that. While V-alt is in the background it doesn't ask; while the NAS is away it
// keeps asking (the app reconnects meanwhile); any other error, such as the NAS not knowing the job, ends it. After
// `within` ms of asking it gives up with "Taking too long", so nothing waits forever. Cancelling the signal ends it
// with an AbortError.
export async function poll(step, { every = 3000, within = 10 * 60_000, signal } = {}) {
  let asked = 0;
  for (;;) {
    if (signal?.aborted) throw signal.reason;
    if (!hidden()) {
      try {
        const done = await step(signal);
        if (done !== undefined && done !== null && done !== false) return done;
      } catch (err) {
        if (!(err instanceof ApiError && err.away)) throw err;
      }
      asked += every;
      if (asked >= within) throw new ApiError("Taking too long.", { timeout: true });
    }
    await sleep(every, signal);
  }
}

// Runs fn every `ms` while V-alt is on screen. Returns the stop function, so `$effect(() => every(ms, fn))` cleans up.
export function every(ms, fn) {
  const t = setInterval(() => { if (!hidden()) fn(); }, ms);
  return () => clearInterval(t);
}
