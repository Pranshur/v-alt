// Choosing a download, as the phone and the TV both show it: node --test test/
import { test } from "node:test";
import assert from "node:assert/strict";
import { castNote, health, qualitiesOf, rankReleases, sizeSpan, suggestedQuality } from "../src/helpers/releases.js";

const v = (res, seeders, size, d = {}) => ({ r: { seeders, size, title: `${res}-${seeders}` }, d: { res, everywhere: false, cast: null, ...d } });

test("the best release first: plays everywhere, then Chromecast, then the most shared", () => {
  const list = [v("1080p", 90, 1), v("1080p", 5, 1, { cast: true }), v("1080p", 1, 1, { everywhere: true }), v("1080p", 50, 1, { cast: false })];
  assert.deepEqual(rankReleases(list).map((x) => x.r.seeders), [1, 5, 90, 50]);
});

test("qualities say what they hold", () => {
  const qs = qualitiesOf([v("720p", 3, 700e6), v("1080p", 9, 2e9, { cast: false }), v("1080p", 4, 1.4e9, { cast: false }), v("4K", 1, 0)]);
  assert.deepEqual(qs.map((q) => q.res), ["4K", "1080p", "720p"]);
  const hd = qs[1];
  assert.equal(hd.count, 2);
  assert.equal(hd.cast, false);
  assert.equal(qs[2].cast, null); // unsure is never shown as "not on Chromecast"
  assert.equal(sizeSpan(hd), "1.4 GB – 2.0 GB");
  assert.equal(sizeSpan(qs[0]), "");
  assert.equal(suggestedQuality(qs), "1080p");
  assert.equal(suggestedQuality(qs.slice(2)), "720p");
});

test("the words", () => {
  assert.deepEqual(castNote(null, true), ["", "Chromecast: unsure"]);
  assert.deepEqual(castNote(true, true), ["good", "Some play on Chromecast"]);
  assert.deepEqual(castNote(false), ["warning", "Not on older Chromecast devices"]);
  assert.deepEqual(health(2), ["critical", "May not finish"]);
  assert.deepEqual(health(50), ["good", "Fast"]);
});
