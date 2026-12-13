import { baseOf, changed, failed, fileURL, listURL, parentOf, patchList, post, toast, ui } from "./data.svelte.js";
import { folderHash, navigate, openLayer } from "./router.svelte.js";
import { animate, visibleImage } from "./motion.js";
import { addUploads } from "./uploads.svelte.js";
import { inApp, playInApp } from "./app.js";

const plural = (n, word) => `${n} ${n === 1 ? word : word + "s"}`;

// The tapped photo grows out of its tile into the viewer.
export function openViewer(items, index) {
  const list = [...items];
  const img = visibleImage(list[index].path);
  const go = () => openLayer("viewer", { items: list, index, flying: !!img });
  if (!img) { go(); return; }
  img.style.viewTransitionName = "hero";
  const vt = animate("photo", () => {
    img.style.viewTransitionName = "";
    go();
  });
  if (!vt) img.style.viewTransitionName = "";
}

const previewable = (e) => ["image", "video", "audio", "pdf", "text"].includes(e.kind);

export function openEntry(entry, media = []) {
  if (entry.dir) return navigate(folderHash(entry.path));
  // In the Android app, a video plays in its player, which plays any kind.
  if (inApp && entry.kind === "video") return void playInApp(entry);
  if (entry.kind === "image" || entry.kind === "video" || entry.kind === "audio") {
    const items = media.includes(entry) ? media : [entry];
    return openViewer(items, items.indexOf(entry));
  }
  if (previewable(entry)) return openViewer([entry], 0);
  location.href = fileURL(entry, true);
}

export const askName = (props) => openLayer("name", props);
export const askConfirm = (props) => openLayer("confirm", props);
export const showInfo = (entry) => openLayer("info", { entry });

export function saveFile(e) {
  const a = document.createElement("a");
  a.href = fileURL(e, true);
  a.download = e.name;
  document.body.append(a);
  a.click();
  a.remove();
}

// Android hands the link to VLC, which streams it through the same private connection.
// VLC opens the film from the NAS, with its subtitles if there are any (VLC's "subtitles_location").
export function vlcLink(e) {
  const url = new URL(fileURL(e), location.href);
  const subs = e.subtitle ? `S.subtitles_location=${encodeURIComponent(new URL(fileURL({ path: e.subtitle }), location.href).href)};` : "";
  return `intent://${url.host}${url.pathname}${url.search}#Intent;scheme=https;package=org.videolan.vlc;type=video/*;${subs}end`;
}

// Films and episodes play in VLC, which plays every kind of file (a browser can't play most MKVs). On Android and
// iPhone the app opens straight onto it; on a computer a one-line playlist is saved, which VLC opens.
export function playInVLC(e) {
  if (inApp) return void playInApp(e);
  const abs = (p) => new URL(fileURL({ path: p }), location.href).href;
  if (/Android/i.test(navigator.userAgent)) return void (location.href = vlcLink(e));
  if (/iPhone|iPad|iPod/i.test(navigator.userAgent) || (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1)) {
    const sub = e.subtitle ? "&sub=" + encodeURIComponent(abs(e.subtitle)) : "";
    return void (location.href = `vlc-x-callback://x-callback-url/stream?url=${encodeURIComponent(abs(e.path))}${sub}`);
  }
  const a = document.createElement("a");
  a.href = URL.createObjectURL(new Blob([`#EXTM3U\n${abs(e.path)}\n`], { type: "audio/x-mpegurl" }));
  a.download = e.name.replace(/\.[^.]+$/, "") + ".m3u";
  a.click();
  setTimeout(() => URL.revokeObjectURL(a.href), 10000);
}

// Trashing something that's shared, or sent as a link, ends that, so the NAS refuses until asked again with confirm.
const askToTrashShared = (err, name, retry) =>
  askConfirm({ title: `Move “${name}” to Trash?`, text: err.message, action: "Move to Trash", run: retry });

export async function moveToTrash(e, confirm = false) {
  // The row disappears at once, and comes back if the NAS refuses.
  const url = listURL(parentOf(e.path));
  patchList(url, (list) => list.filter((x) => x.path !== e.path));
  try {
    const res = await post("api/trash", { path: e.path, confirm });
    changed();
    toast(`"${e.name}" moved to Trash`, {
      label: "Undo",
      run: async () => {
        try { await post("api/restore", { id: res.id }); changed(); } catch (err) { failed(err); }
      },
    });
  } catch (err) {
    changed();
    if (err.status === 409) return askToTrashShared(err, e.name, () => moveToTrash(e, true));
    failed(err);
    throw err;
  }
}

export async function trashMany(entries, confirm = false) {
  let res;
  try {
    res = await post("api/trash/batch", { paths: entries.map((e) => e.path), confirm });
  } catch (err) {
    if (err.status !== 409) throw err;
    return askToTrashShared(err, entries.length === 1 ? entries[0].name : plural(entries.length, "item"), () => trashMany(entries, true));
  }
  changed();
  const n = res.ids.length;
  toast(`${plural(n, "item")} moved to Trash${res.failed ? `, ${res.failed} failed` : ""}`, {
    label: "Undo",
    run: async () => {
      try { await post("api/restore/batch", { ids: res.ids }); changed(); } catch (err) { failed(err); }
    },
  });
}

export async function moveMany(entries, dest) {
  const res = await post("api/move", { paths: entries.map((e) => e.path), dest });
  changed();
  toast(`${plural(res.moved, "item")} moved to ${dest ? baseOf(dest) : "Files"}${res.failed ? `, ${res.failed} couldn't move` : ""}`);
}

export async function copyMany(entries, dest) {
  toast(`Copying ${plural(entries.length, "item")}…`);
  const res = await post("api/copy", { paths: entries.map((e) => e.path), dest });
  changed();
  toast(`${plural(res.copied, "item")} copied to ${dest ? baseOf(dest) : "Files"}${res.failed ? `, ${res.failed} couldn't copy` : ""}`);
}

export async function setStar(entries, on) {
  await post("api/star", { paths: entries.map((e) => e.path), on });
  for (const e of entries) e.star = on;
  changed();
  toast(on ? `${plural(entries.length, "item")} starred` : `Star removed from ${plural(entries.length, "item")}`);
}

export async function downloadMany(entries) {
  if (entries.length === 1 && !entries[0].dir) return saveFile(entries[0]);
  const { id } = await post("api/zip", { paths: entries.map((e) => e.path) });
  const a = document.createElement("a");
  a.href = `api/zip?id=${id}`;
  document.body.append(a);
  a.click();
  a.remove();
  toast("Download started");
}

// Into Private, behind its PIN. The first time, there's no PIN yet: the toast leads there to set one.
export async function makePrivate(entries) {
  try {
    const res = await post("api/private/add", { paths: entries.map((e) => e.path) });
    changed();
    toast(`${plural(res.moved, "item")} made private${res.failed ? `, ${res.failed} couldn't move` : ""}`);
  } catch (err) {
    if (err.status !== 409) throw err;
    toast("Set a PIN first", { label: "Set PIN", run: () => navigate("#/private") });
  }
}

export const pickDestination = (entries, mode, then) => openLayer("picker", { entries, mode, then });

export function itemMenu(e) {
  const items = [];
  if (!e.dir) items.push({ icon: "download", label: "Download", run: () => saveFile(e) });
  items.push({ icon: "info", label: "Info", next: () => showInfo(e) });
  // The owner can get any earlier copy back from the backup.
  if (ui.me?.role !== "member") items.push({ icon: "restore", label: "Previous versions", next: () => openLayer("versions", { entry: e }) });
  // Your own files and folders can be shared, not ones shared with you or people's spaces.
  if (!/^(Shared|Users)(\/|$)/.test(e.path)) items.push({ icon: "users", label: "Share", next: () => openLayer("share", { entry: e }) });
  items.push({ icon: e.star ? "star-on" : "star", label: e.star ? "Remove star" : "Star", run: () => setStar([e], !e.star) });
  items.push({
    icon: "rename", label: "Rename", next: () => askName({
      title: "Rename", initial: e.name, action: "Rename",
      submit: async (name) => { await post("api/rename", { path: e.path, name }); changed(); },
    }),
  });
  items.push({ icon: "move", label: "Move to…", next: () => pickDestination([e], "move") });
  items.push({ icon: "copy", label: "Copy to…", next: () => pickDestination([e], "copy") });
  if (!/^(Shared|Users)(\/|$)/.test(e.path)) items.push({ icon: "lock", label: "Make private", run: () => makePrivate([e]).catch(failed) });
  items.push({ icon: "trash", label: "Move to Trash", danger: true, run: () => moveToTrash(e).catch(() => {}) });
  openLayer("sheet", { title: e.name, items });
}

function pick(path, folder) {
  const input = document.createElement("input");
  input.type = "file";
  input.multiple = true;
  if (folder) input.webkitdirectory = true;
  input.addEventListener("change", () => addUploads([...input.files], path));
  input.click();
}

export function addMenu(path) {
  openLayer("sheet", {
    title: "Add to " + (path ? baseOf(path) : "Files"),
    items: [
      { icon: "upload", label: "Upload files", run: () => pick(path, false) },
      { icon: "folder", label: "Upload a folder", run: () => pick(path, true) },
      {
        icon: "newfolder", label: "New folder", next: () => askName({
          title: "New folder", initial: "", action: "Create",
          submit: async (name) => { await post("api/mkdir", { path, name }); changed(); },
        }),
      },
    ],
  });
}

