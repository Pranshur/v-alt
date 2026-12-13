// My List: films and series to watch later, kept on the NAS for each person, on every device.
import { failed, get, post, toast } from "./data.svelte.js";

export const myList = $state({ items: null });
let asked = false;

export function loadMyList() {
  if (asked) return;
  asked = true;
  get("api/mylist").then((d) => (myList.items = d.items || [])).catch(() => (myList.items = []));
}

export const onMyList = (id) => !!id && (myList.items || []).some((x) => x.id === id);

// Adds a title (from the film database: id "movie:603") or takes it off, at once on screen.
export async function toggleMyList(x) {
  if (!x?.id) return;
  const on = !onMyList(x.id);
  const before = myList.items;
  myList.items = on ? [{ id: x.id, kind: x.kind, title: x.title, year: x.year || "", poster: x.poster || "" }, ...(before || [])] : (before || []).filter((y) => y.id !== x.id);
  try {
    const d = await post("api/mylist", { id: x.id, kind: x.kind, title: x.title, year: String(x.year || ""), poster: x.poster || "", on });
    myList.items = d.items;
    toast(on ? "Added to My List" : "Removed from My List");
  } catch (err) {
    myList.items = before;
    failed(err);
  }
}
