// What of yours is shared with people, or out as a live link, for the badges in Files. Asked for when Files changes,
// and again after sharing.
import { get, ui } from "./data.svelte.js";

export const marks = $state({ people: new Set(), links: new Set() });

let asked = null;
export function loadMarks(force = false) {
  if (!force && asked === ui.version) return;
  asked = ui.version;
  get("api/shared-paths")
    .then((d) => {
      marks.people = new Set(d.people);
      marks.links = new Set(d.links);
    })
    .catch(() => {});
}
