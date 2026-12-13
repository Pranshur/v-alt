// V-alt on a TV, driven by a remote: the arrows move to the nearest thing that can be pressed in that direction, OK
// presses it, and Back (from the app) closes whatever is open on top first. While a sheet or menu is open, the arrows
// stay inside it. Only on a TV; phones and computers are untouched.
import { fromApp } from "./app.js";

const FOCUSABLE = 'a[href], button:not([disabled]), input:not([disabled]), select, textarea, [tabindex]:not([tabindex="-1"]), [role="button"], [role="tab"], [role="radio"], [role="switch"], [role="slider"]';
// Anything open on top of the page: a sheet or menu, a dialog, a title's page, the viewer.
const LAYERS = ".scrim, .dl-scrim, .viewer, [role=\"dialog\"], [role=\"alertdialog\"]";

// The top layer open (a sheet, a menu, a viewer), or the page.
function scope() {
  const open = [...document.querySelectorAll(LAYERS)].filter(visible);
  return open.at(-1) || document.body;
}

function visible(el) {
  const r = el.getBoundingClientRect();
  if (!r.width || !r.height) return false;
  const st = getComputedStyle(el);
  return st.visibility !== "hidden" && st.display !== "none" && +st.opacity !== 0;
}

// What the remote can land on: shown, able to take focus (a label marked as a button but not focusable isn't), and
// not the TV's own menu or Media screens, which take the remote themselves.
function candidates() {
  return [...scope().querySelectorAll(FOCUSABLE)].filter((el) => el.tabIndex >= 0 && visible(el) && !el.closest("[inert], [aria-hidden='true'], .tv-bar, .tv-app"));
}

// The nearest in a direction: straight ahead counts most; off to the side counts against it.
function nearest(from, dir) {
  const a = from.getBoundingClientRect();
  const ax = a.left + a.width / 2, ay = a.top + a.height / 2;
  let best = null, bestScore = Infinity;
  for (const el of candidates()) {
    if (el === from || el.contains(from) || from.contains(el)) continue;
    const b = el.getBoundingClientRect();
    const bx = b.left + b.width / 2, by = b.top + b.height / 2;
    let along, across;
    if (dir === "ArrowRight") { along = b.left - a.right; across = by - ay; if (bx <= ax + 1) continue; }
    else if (dir === "ArrowLeft") { along = a.left - b.right; across = by - ay; if (bx >= ax - 1) continue; }
    else if (dir === "ArrowDown") { along = b.top - a.bottom; across = bx - ax; if (by <= ay + 1) continue; }
    else { along = a.top - b.bottom; across = bx - ax; if (by >= ay - 1) continue; }
    const score = Math.max(0, along) + Math.abs(across) * 2.5;
    if (score < bestScore) { bestScore = score; best = el; }
  }
  return best;
}

function focusOn(el) {
  el.focus({ preventScroll: true });
  el.scrollIntoView({ block: "nearest", inline: "nearest", behavior: "smooth" });
}

// Where to start when nothing is focused yet: the first thing in the open layer, or in the page's main part.
function first() {
  const c = candidates();
  // A page's main action (Play, Get, Done) where it has one; otherwise its first thing that isn't the tab bar.
  return c.find((el) => el.matches(".media-play, .lib-play, .nf-primary, .pill.primary")) || c.find((el) => !el.closest(".nav") && !el.matches(".tp-back")) || c[0];
}

// With the TV's frame (a rail and Media beside V-alt's pages), the arrows here are only the pages'.
const pageHasRemote = () => !document.documentElement.classList.contains("tv-shell") || document.documentElement.dataset.tvFocus === "page";

function onKey(ev) {
  if (!pageHasRemote()) return;
  const k = ev.key;
  const t = document.activeElement;
  const typing = t && (t.tagName === "TEXTAREA" || (t.tagName === "INPUT" && !["checkbox", "radio", "range", "button"].includes(t.type)));
  if (k.startsWith("Arrow")) {
    // In a text box, left and right move the cursor; up and down leave it.
    if (typing && (k === "ArrowLeft" || k === "ArrowRight")) return;
    // A slider takes left and right itself.
    if (t?.getAttribute?.("role") === "slider" || t?.type === "range") { if (k === "ArrowLeft" || k === "ArrowRight") return; }
    ev.preventDefault();
    const inScope = t && t !== document.body && scope().contains(t);
    const next = inScope ? nearest(t, k) : first();
    if (next) focusOn(next);
    // Nothing further up in a page (not a sheet): the menu at the top.
    else if (k === "ArrowUp" && scope() === document.body) window.dispatchEvent(new Event("tv-up-edge"));
  } else if ((k === "Enter" || k === " ") && !typing) {
    // OK presses what the remote is on, whatever it is (a remote's OK isn't always a keyboard's Enter to a button).
    if (!t || t === document.body || !scope().contains(t)) { const f = first(); if (f) focusOn(f); ev.preventDefault(); return; }
    if (t.tagName === "SELECT" || (t.tagName === "INPUT" && ["checkbox", "radio"].includes(t.type) && k === " ")) return;
    ev.preventDefault();
    if (!ev.repeat) t.click();
  }
}

// Back from the app: a sheet or menu open on top closes first (as a tap outside it would); says whether it did.
fromApp("Back", () => {
  const open = [...document.querySelectorAll(".scrim, .dl-scrim")].filter(visible).at(-1);
  if (!open) return false;
  open.dispatchEvent(new MouseEvent("click", { bubbles: true }));
  return true;
});

export function startTV() {
  document.documentElement.classList.add("tv");
  // The ring shows from the start: where the remote is, before the first press.
  setTimeout(() => { if (!pageHasRemote()) return; const f = first(); if (f && (document.activeElement === document.body || !document.activeElement)) focusOn(f); }, 1200);
  window.addEventListener("keydown", onKey, true);
  // Something new on screen (a page, a sheet): the remote starts there, not lost behind it.
  // Into a page from the rail: its first thing.
  window.addEventListener("tv-enter-page", () => { const f = first(); if (f) focusOn(f); });
  new MutationObserver(() => {
    if (!pageHasRemote()) return;
    const t = document.activeElement;
    if (!t || t === document.body || !scope().contains(t) || !visible(t)) {
      const f = first();
      if (f) f.focus({ preventScroll: true });
    }
  }).observe(document.body, { childList: true, subtree: true });
}
