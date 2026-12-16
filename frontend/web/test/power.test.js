// Turning off, ejecting and mounting again, against a stand-in NAS: node --test test/
import { test } from "node:test";
import assert from "node:assert/strict";
import { powerDown, mountDrive } from "../src/helpers/logic.js";

// A stand-in poll: asks straight away, again and again, until there's an answer.
const poll = async (step) => { for (let i = 0; i < 50; i++) { const v = await step(undefined); if (v !== undefined) return v; } throw Object.assign(new Error("Taking too long."), { timeout: true }); };

test("ejecting is done once the NAS says ejected", async () => {
  const states = ["stopping", "stopping", "ejected"];
  const net = { ask: async () => ({ ok: true }), poll, get: async () => ({ care: { power: { state: states.shift() } } }) };
  assert.deepEqual(await powerDown("eject", net), { stage: "done" });
});

test("ejecting says why it failed", async () => {
  const net = { ask: async () => ({ ok: true }), poll, get: async () => ({ care: { power: { state: "failed", error: "The drive is busy. Nothing was lost; try again." } } }) };
  assert.deepEqual(await powerDown("eject", net), { stage: "failed", error: "The drive is busy. Nothing was lost; try again." });
  const refused = { ask: async () => ({ ok: false, error: "No." }), poll, get: async () => ({}) };
  assert.deepEqual(await powerDown("eject", refused), { stage: "failed", error: "No." });
});

test("turning off is done once the NAS stops answering three times running", async () => {
  let asks = 0;
  const answers = [true, false, true, false, false, false];
  const net = { post: async () => ({}), poll, get: async () => { asks++; if (answers.shift()) return { care: { power: { state: "stopping" } } }; throw new Error("unreachable"); } };
  assert.deepEqual(await powerDown("off", net, { settle: 0 }), { stage: "done" });
  assert.equal(asks, 6); // a missed answer in between doesn't count
});

test("closing the page mid-way ends quietly", async () => {
  const net = { ask: async () => ({ ok: true }), poll, get: async () => ({ care: { power: { state: "stopping" } } }) };
  assert.equal(await powerDown("eject", net, { still: () => false }), null);
});

test("mounting again: back, refused, or slow", async () => {
  const back = { ask: async () => ({ ok: true }), poll, get: async (url) => (url === "api/care" ? { care: { power: {} } } : { storage: true }) };
  assert.deepEqual(await mountDrive(back), { back: true });
  const gone = { ask: async () => ({ ok: true }), poll, get: async () => ({ care: { power: { state: "ejected" } } }) };
  assert.deepEqual(await mountDrive(gone), { error: "The drive couldn't be mounted." });
  const slow = { ask: async () => ({ ok: true }), poll, get: async () => null };
  assert.deepEqual(await mountDrive(slow), { slow: true });
});
