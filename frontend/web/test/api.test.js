// The NAS client, against a stand-in network: node --test test/
import { test, beforeEach } from "node:test";
import assert from "node:assert/strict";
import { get, post, poll, ApiError, useNetwork, whenLost } from "../src/helpers/logic.js";

let lost;
beforeEach(() => { lost = 0; whenLost(() => lost++); });

const answer = (status, body) => async () => new Response(JSON.stringify(body), { status });
const hang = (url, init) => new Promise((_, reject) => init.signal.addEventListener("abort", () => reject(init.signal.reason)));

test("returns V-alt's answer and sends its headers", async () => {
  let seen;
  useNetwork(async (url, init) => { seen = init; return new Response('{"ok":1}'); });
  assert.deepEqual(await post("api/x", { a: 1 }, { headers: { "X-Private": "k" } }), { ok: 1 });
  assert.equal(seen.headers["X-Vault"], "1");
  assert.equal(seen.headers["X-Private"], "k");
  assert.equal(seen.body, '{"a":1}');
});

test("V-alt saying no is an error with its message, and the NAS isn't lost", async () => {
  useNetwork(answer(404, { error: "No such job." }));
  await assert.rejects(get("api/x"), (e) => e instanceof ApiError && e.status === 404 && e.message === "No such job." && !e.away);
  assert.equal(lost, 0);
});

test("no network means the NAS is lost", async () => {
  useNetwork(async () => { throw new TypeError("Failed to fetch"); });
  await assert.rejects(get("api/x"), (e) => e.unreachable && e.away);
  assert.equal(lost, 1);
});

test("502 to 504 and the offline flag mean the NAS is lost", async () => {
  useNetwork(answer(502, {}));
  await assert.rejects(get("api/x"), (e) => e.away);
  useNetwork(answer(503, { offline: true, error: "The drive isn't connected." }));
  await assert.rejects(get("api/x"), (e) => e.offline);
  assert.equal(lost, 3);
});

test("a call that hangs gives up at its time limit", async () => {
  useNetwork(hang);
  const t = Date.now();
  await assert.rejects(get("api/x", { timeout: 50 }), (e) => e.timeout && e.message === "The NAS is taking too long.");
  assert.ok(Date.now() - t < 1000);
  assert.equal(lost, 1);
});

test("cancelling is not an error about the NAS", async () => {
  useNetwork(hang);
  const c = new AbortController();
  const p = get("api/x", { signal: c.signal });
  c.abort();
  await assert.rejects(p, (e) => e.name === "AbortError");
  assert.equal(lost, 0);
});

test("poll waits until the job is done, riding out the NAS going away", async () => {
  const replies = [{ state: "running" }, "away", { state: "running" }, { state: "done", n: 3 }];
  useNetwork(async () => {
    const r = replies.shift();
    if (r === "away") throw new TypeError("Failed to fetch");
    return new Response(JSON.stringify(r));
  });
  const done = await poll(async () => { const s = await get("api/job"); return s.state === "done" ? s : undefined; }, { every: 5 });
  assert.equal(done.n, 3);
});

test("poll ends when the NAS doesn't know the job", async () => {
  useNetwork(answer(404, { error: "Unknown restore." }));
  await assert.rejects(poll(() => get("api/job"), { every: 5 }), (e) => e.status === 404);
});

test("poll gives up instead of waiting forever", async () => {
  useNetwork(answer(200, { state: "running" }));
  await assert.rejects(poll(async () => { await get("api/job"); }, { every: 5, within: 30 }), (e) => e.message === "Taking too long.");
});

test("poll stops when its page closes", async () => {
  useNetwork(answer(200, {}));
  const c = new AbortController();
  const p = poll(async () => undefined, { every: 20, signal: c.signal });
  setTimeout(() => c.abort(), 30);
  await assert.rejects(p, (e) => e.name === "AbortError");
});

test("a streamed answer comes back open, and a refusal is still an error", async () => {
  useNetwork(async () => new Response("line1\nline2\n"));
  const res = await get("api/search", { stream: true, timeout: 20 });
  await new Promise((r) => setTimeout(r, 40)); // past the time limit: it covers only the start
  assert.equal(await res.text(), "line1\nline2\n");
  useNetwork(answer(400, { error: "Type something." }));
  await assert.rejects(get("api/search", { stream: true }), (e) => e.message === "Type something.");
});
