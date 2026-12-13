// Page and photo transitions, using the browser's own View Transitions so they stay smooth on a phone.
import { flushSync, tick } from "svelte";

const reduced = () => window.matchMedia("(prefers-reduced-motion: reduce)").matches;
const canAnimate = () => !!document.startViewTransition && !reduced() && !document.hidden;

export function animate(kind, update) {
  if (!canAnimate()) { update(); return null; }
  const root = document.documentElement;
  root.dataset.nav = kind;
  const vt = document.startViewTransition(async () => {
    update();
    flushSync();
    await tick();
  });
  vt.finished.catch(() => {}).finally(() => { if (root.dataset.nav === kind) delete root.dataset.nav; });
  vt.ready.catch(() => {});
  vt.updateCallbackDone.catch(() => {});
  return vt;
}

const tileImage = (path) => document.querySelector(`[data-path="${CSS.escape(path)}"] img`);

// A tile only flies if it's actually on screen.
export function visibleImage(path) {
  const img = tileImage(path);
  if (!img) return null;
  const r = img.getBoundingClientRect();
  return r.bottom > 0 && r.top < window.innerHeight ? img : null;
}
