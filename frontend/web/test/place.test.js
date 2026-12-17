// Where someone is in a title, as the TV (and the phone) read it: node --test test/
import { test } from "node:test";
import assert from "node:assert/strict";
import { nextUp, placeLine } from "../src/helpers/logic.js";

const eps = [{ path: "e1" }, { path: "e2" }, { path: "e3" }];
const at = (m) => (p) => m[p];

test("the next episode: the first, the one under way, or the one after the last watched", () => {
  assert.equal(nextUp(eps, at({})).path, "e1");
  assert.equal(nextUp(eps, at({ e2: { resumeAt: 30 } })).path, "e2");
  assert.equal(nextUp(eps, at({ e1: { watched: true }, e2: { watched: true } })).path, "e3");
  assert.equal(nextUp(eps, at({ e3: { watched: true } })).path, "e3");
  assert.equal(nextUp(eps, at({ e1: { watched: true }, e2: { resumeAt: 5 } })).path, "e2");
});

test("where someone is, in words", () => {
  assert.equal(placeLine(null), "");
  assert.equal(placeLine({ watched: true }), "Watched");
  assert.equal(placeLine({ resumeAt: 60, position: 600, duration: 1320 }), "12 min left");
  assert.equal(placeLine({ resumeAt: 60, position: 1300, duration: 1320 }), "1 min left");
});
