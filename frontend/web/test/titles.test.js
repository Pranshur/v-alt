// Release names, as both readers must read them: this one (what the phone and TV show and pick) and the NAS's
// (backend/media/titles.go, tested on the same file), which picks the episode out of a pack.
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { describe } from "../src/helpers/logic.js";

const cases = JSON.parse(readFileSync(new URL("../../../backend/testdata/release-names.json", import.meta.url)));

test("release names read as the NAS reads them", () => {
  const wrong = [];
  for (const c of cases) {
    const d = describe(c.name.replace(/\.(mkv|mp4)$/, ""));
    const got = { title: d.title, year: d.year || "", season: d.season || 0, episode: d.episode ?? d.absolute ?? 0 };
    const want = { title: c.title, year: c.year, season: c.season, episode: c.episode };
    if (JSON.stringify(got) !== JSON.stringify(want)) wrong.push(`${c.name}: ${JSON.stringify(got)}, want ${JSON.stringify(want)}`);
  }
  assert.deepEqual(wrong, []);
});

test("a search finds titles by any of its words, words kept apart", async () => {
  const { searchedFor } = await import("../src/helpers/logic.js");
  assert.equal(searchedFor("glass tide", "The Glass and the Tide"), true);
  assert.equal(searchedFor("Glass and the Tide", "The Glass and the Tide"), true);
  assert.equal(searchedFor("glas", "Glassworks"), true);
  assert.equal(searchedFor("ashfall", "Kaze Kun Hu", "Moonrise"), false);
  assert.equal(searchedFor("ashfall 66", "Ashfall"), true);
  assert.equal(searchedFor("12", "Anything"), true);
});

test("one film however the sites spell it", async () => {
  const { sameName } = await import("../src/helpers/logic.js");
  const one = sameName("Lantern Bay: The Keeper & the Tide");
  for (const s of ["Lantern Bay The Keeper And The Tide", "Lantern Bay The Keeper the Tide", "Lantern Bay The Keeper &amp; the Tide", "Lantern Bay The Keeper amp The Tide"]) assert.equal(sameName(s), one, s);
  assert.equal(sameName("Orbit&#039;s Edge"), sameName("Orbit's Edge"));
  assert.equal(sameName("Orbit 039 s Edge"), sameName("Orbit's Edge"));
  assert.equal(sameName("Orbit\\'s Edge"), sameName("Orbit's Edge"));
  assert.notEqual(sameName("Orbit's Edge 2"), sameName("Orbit's Edge"));
});
