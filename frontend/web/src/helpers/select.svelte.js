// Multi-select. Long-press starts it, and keeping your finger down and dragging selects everything you pass over.
import { SvelteSet } from "svelte/reactivity";
import { closeLayer, layers, openLayer } from "./router.svelte.js";

export const selection = new SvelteSet();
export const sel = $state({ order: [] });
let anchor = -1;
let dragBase = null;
let frame = 0;
let lastY = 0;

export const isSelecting = () => layers.some((l) => l.kind === "select");
// Browsers refuse vibration until you've tapped once, so it's only tried after that.
const buzz = (ms = 10) => { try { if (navigator.userActivation?.hasBeenActive) navigator.vibrate?.(ms); } catch { /* no vibration here */ } };

export function setOrder(entries) { sel.order = entries; }
const indexOf = (path) => sel.order.findIndex((e) => e.path === path);
export const selectedEntries = () => sel.order.filter((e) => selection.has(e.path));

export async function beginSelect(entry, { drag = false } = {}) {
  if (!isSelecting()) {
    selection.clear();
    await openLayer("select", {});
  }
  selection.add(entry.path);
  anchor = indexOf(entry.path);
  buzz();
  if (drag) startDrag();
}

export function toggle(entry) {
  if (selection.has(entry.path)) selection.delete(entry.path); else selection.add(entry.path);
  anchor = indexOf(entry.path);
  buzz(6);
  if (!selection.size) endSelect();
}

// Shift-click on a computer selects everything between.
function extendTo(entry) {
  const to = indexOf(entry.path);
  if (anchor < 0 || to < 0) return toggle(entry);
  const [a, b] = anchor < to ? [anchor, to] : [to, anchor];
  for (let i = a; i <= b; i++) selection.add(sel.order[i].path);
}

export function selectAll() {
  if (selection.size === sel.order.length) { selection.clear(); return; }
  for (const e of sel.order) selection.add(e.path);
}

export async function endSelect() {
  stopDrag();
  while (isSelecting()) await closeLayer();
  selection.clear();
}

function pathAt(x, y) {
  return document.elementFromPoint(x, y)?.closest?.("[data-path]")?.dataset.path ?? null;
}

function applyDrag(x, y) {
  const p = pathAt(x, y);
  if (p === null || !dragBase) return;
  const to = indexOf(p);
  if (to < 0 || anchor < 0) return;
  const [a, b] = anchor < to ? [anchor, to] : [to, anchor];
  const want = new Set(dragBase);
  for (let i = a; i <= b; i++) want.add(sel.order[i].path);
  let grew = false;
  for (const path of [...selection]) if (!want.has(path)) selection.delete(path);
  for (const path of want) if (!selection.has(path)) { selection.add(path); grew = true; }
  if (grew) buzz(4);
}

let lastX = 0;
function autoScroll() {
  frame = 0;
  if (!dragBase) return;
  const edge = 90, h = window.innerHeight;
  const speed = lastY < edge ? -(edge - lastY) / 4 : lastY > h - edge ? (lastY - (h - edge)) / 4 : 0;
  if (speed) {
    window.scrollBy(0, speed);
    applyDrag(lastX, lastY);
  }
  frame = requestAnimationFrame(autoScroll);
}

const onTouchMove = (ev) => {
  if (!dragBase) return;
  // Stops the page scrolling under your finger while you're selecting.
  ev.preventDefault();
  const t = ev.touches[0];
  lastX = t.clientX; lastY = t.clientY;
  applyDrag(lastX, lastY);
};
const onTouchEnd = () => stopDrag();

function startDrag() {
  dragBase = new Set(selection);
  lastY = window.innerHeight / 2;
  if (!frame) frame = requestAnimationFrame(autoScroll);
}
function stopDrag() {
  dragBase = null;
  if (frame) { cancelAnimationFrame(frame); frame = 0; }
}

document.addEventListener("touchmove", onTouchMove, { passive: false });
document.addEventListener("touchend", onTouchEnd);
document.addEventListener("touchcancel", onTouchEnd);

// Shared press handling for rows and tiles.
export function pressHandlers(entry, open) {
  let timer = null, sx = 0, sy = 0, fired = false;
  const cancel = () => { clearTimeout(timer); timer = null; };
  return {
    onpointerdown(ev) {
      fired = false;
      if (ev.pointerType === "mouse") return;
      sx = ev.clientX; sy = ev.clientY;
      timer = setTimeout(() => { timer = null; fired = true; beginSelect(entry, { drag: true }); }, 380);
    },
    onpointermove(ev) { if (timer && Math.hypot(ev.clientX - sx, ev.clientY - sy) > 9) cancel(); },
    onpointerup: cancel,
    onpointercancel: cancel,
    oncontextmenu(ev) { ev.preventDefault(); if (ev.pointerType !== "touch" && !fired && !timer) beginSelect(entry); cancel(); },
    onclick(ev) {
      if (fired) { fired = false; return; }
      if (ev.shiftKey && isSelecting()) return extendTo(entry);
      if (ev.ctrlKey || ev.metaKey) return isSelecting() ? toggle(entry) : beginSelect(entry);
      if (isSelecting()) return toggle(entry);
      open();
    },
  };
}
