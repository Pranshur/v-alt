// What's downloading to the NAS, as the phone and the TV both read it: node --test test/
import { test } from "node:test";
import assert from "node:assert/strict";
import { arrived, downloadState, groupDownloads, onItsWay, timeLeft } from "../src/helpers/logic.js";

const t = (id, name, progress, extra = {}) => ({ id, name, progress, size: 100, eta: 600, status: 4, error: "", kind: "movie", ...extra });

test("progress is weighted by size; the longest time left; paused only when all are", () => {
  const s = downloadState([t(1, "A", 0.5, { size: 300 }), t(2, "B", 0, { status: 0, eta: -1 })]);
  assert.equal(s.progress, 150 / 400);
  assert.equal(s.eta, 600);
  assert.equal(s.paused, false);
  assert.equal(downloadState([t(1, "A", 0.2, { status: 0 })]).paused, true);
  assert.equal(downloadState([t(1, "A", 0.5, { size: 0 }), t(2, "B", 1, { size: 0 })]).progress, 0.75);
});

test("arrived: one on its way that reached 100% or left the list; a stuck one isn't on its way", () => {
  const before = [t(1, "A", 0.5), t(2, "B", 0.3, { error: "No space" })];
  assert.equal(arrived(before, [t(1, "A", 0.6)]), false);
  assert.equal(arrived(before, [t(1, "A", 1)]), true);
  assert.equal(arrived(before, []), true);
  assert.equal(arrived([t(2, "B", 0.3, { error: "x" })], []), false);
  assert.equal(onItsWay(t(3, "C", 1)), false);
});

test("grouped under titles, finished ones left out, by kind", () => {
  const list = [t(1, "Orbit.2021.1080p.mkv", 0.5), t(2, "Some.Show.S01E01.mkv", 0.2, { kind: "tv" }), t(3, "Some.Show.S01E02.mkv", 0.4, { kind: "tv" }), t(4, "Done.2020.mkv", 1)];
  const g = groupDownloads(list);
  assert.equal(g.length, 2);
  assert.equal(g.find((x) => x.kind === "tv").count, 2);
  assert.equal(groupDownloads(list, "movie").length, 1);
});

test("time left in words", () => {
  assert.equal(timeLeft(-1), "");
  assert.equal(timeLeft(30), "under a minute left");
  assert.equal(timeLeft(600), "10 min left");
  assert.equal(timeLeft(3900), "1 h 5 min left");
  assert.equal(timeLeft(90000), "more than a day left");
  assert.equal(timeLeft(8640000), "");
});

test("the download queue: the one downloading first, then by place; finished ones left out", async () => {
  const { downloadQueue, moved } = await import("../src/helpers/logic.js");
  const q = downloadQueue([t(1, "A", 0.2, { status: 3, queue: 2 }), t(2, "B", 0.5, { status: 4, queue: 1 }), t(3, "C", 0, { status: 0, queue: 0 }), t(4, "D", 1, { queue: 3 })]);
  assert.deepEqual(q.map((x) => x.id), [2, 3, 1]);
  assert.deepEqual(moved(["a", "b", "c", "d"], 3, 0), ["d", "a", "b", "c"]);
  assert.deepEqual(moved(["a", "b", "c"], 0, 9), ["b", "c", "a"]);
});
