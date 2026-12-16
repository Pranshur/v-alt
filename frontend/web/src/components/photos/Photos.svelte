<script>
  import { tick } from "svelte";
  import SettingsButton from "../common/SettingsButton.svelte";
  import Empty from "../common/Empty.svelte";
  import Tile from "../files/Tile.svelte";
  import FolderCard from "../files/FolderCard.svelte";
  import Icon from "../common/Icon.svelte";
  import VirtualRows from "../common/VirtualRows.svelte";
  import { load, parentOf, ui } from "../../helpers/state.svelte.js";
  import { navigate, savedScroll } from "../../helpers/state.svelte.js";
  import { setOrder } from "../../helpers/state.svelte.js";
  import { prefs, setPref } from "../../helpers/state.svelte.js";
  import { setGlow, thumbURL } from "../../helpers/state.svelte.js";

  // Albums first: the NAS holds folders people sorted themselves; by month is the second way in.
  const timeline = $derived(prefs.photosBy === "timeline");
  // Photos or videos: one at a time, like a phone's gallery. Films and series are Media's, so they're never here.
  const videos = $derived(prefs.galleryKind === "video");
  const monthName = (t) => new Date(t * 1000).toLocaleDateString(undefined, { timeZone: "UTC", month: "long", year: "numeric" });

  let all = $state(null);
  const entries = $derived(all && all.filter((e) => e.kind === (videos ? "video" : "image")));
  let error = $state(null);
  let width = $state(0);
  let restored = false;

  // Timeline: newest first, by the month each photo was taken. Albums: by the folder they live in.
  const groups = $derived.by(() => {
    const map = new Map();
    for (const e of entries || []) {
      const d = monthName(e.taken || e.mtime);
      if (!map.has(d)) map.set(d, []);
      map.get(d).push(e);
    }
    const list = [...map];
    return list;
  });

  // Albums: one cover per folder, newest first. Tapping one opens just that album.
  const albums = $derived.by(() => {
    const map = new Map();
    for (const e of entries || []) {
      const d = parentOf(e.path);
      if (!map.has(d)) map.set(d, []);
      map.get(d).push(e);
    }
    return [...map].map(([dir, items]) => {
      const parts = dir.split("/").filter(Boolean);
      const photos = items;
      const pick = photos.length > 4 ? [0, 1, 2, 3].map((k) => photos[Math.floor((k * photos.length) / 4)]) : photos;
      return {
        name: parts.length > 1 ? parts.slice(1).join(" · ") : parts[0] || "Files",
        path: dir, dir: true, kind: "dir", mtime: 0, count: items.length,
        covers: pick.map((x) => x.path), newest: Math.max(...items.map((x) => x.taken || x.mtime)),
      };
    }).sort((a, b) => b.newest - a.newest);
  });

  // The newest album's cover lights the top of the page.
  $effect(() => { const c = albums[0]?.covers?.[0]; if (c) setGlow("photos", { img: thumbURL(c, 0) }); });

  const albumRows = $derived.by(() => {
    // This grid sits inside the page's own margin, so it adds none of its own.
    const w = width || 360, pad = 0, inner = w;
    const cols = w < 720 ? 2 : Math.max(3, Math.floor(inner / 240)), gap = 10;
    const cw = Math.floor((inner - gap * (cols - 1)) / cols), ch = Math.round(cw * 1.25) + 10 + gap; // a tall 4:5 cover with its name on it, and its stacked edges
    const out = [];
    for (let i = 0; i < albums.length; i += cols) out.push({ key: "a" + albums[i].path, h: ch, items: albums.slice(i, i + cols), cols, cw, gap, pad });
    return out;
  });
  const openAlbum = (a) => navigate("#/album/" + encodeURIComponent(a.path));

  const rows = $derived.by(() => {
    const out = [];
    const w = width || 360;
    const cols = w < 720 ? Math.max(3, Math.floor(w / 112)) : Math.floor(w / 168);
    const gap = 2;
    const size = Math.floor((w - gap * (cols - 1)) / cols);
    for (const [dir, items] of groups) {
      const parts = dir.split("/").filter(Boolean);
      const shown = dir;
      out.push({ key: "h" + dir, h: 46, kind: "head", dir, shown, count: items.length });
      for (let i = 0; i < items.length; i += cols) {
        out.push({ key: "g" + items[i].path, h: size + gap, kind: "tiles", items: items.slice(i, i + cols), all: items, cols, gap, size });
      }
    }
    return out;
  });

  $effect(() => { if (entries && timeline) setOrder(groups.flatMap(([, items]) => items)); });

  async function refresh() {
    try {
      await load("api/photos", (d) => {
        all = d.entries;
        error = null;
        if (!restored) { restored = true; tick().then(() => window.scrollTo(0, savedScroll())); }
      });
    } catch (err) { if (!all) error = err; }
  }
  let lastVersion = ui.version;
  $effect(() => { if (ui.version !== lastVersion) { lastVersion = ui.version; refresh(); } });
  refresh();
</script>

<header class="top">
  <div class="top-title">
    <h1>Gallery</h1>
    <span class="readout">{#if entries}{timeline ? `${entries.length} ${videos ? (entries.length === 1 ? "video" : "videos") : entries.length === 1 ? "photo" : "photos"}` : `${albums.length} ${albums.length === 1 ? "album" : "albums"}`}{/if}</span>
  </div>
  <button class="square" aria-label="Search" onclick={() => navigate("#/search/")}><Icon name="search" /></button>
  <SettingsButton />
</header>
<!-- One switch: albums, every photo by date, or videos. -->
<div class="seg wide" role="tablist" aria-label="Arrange">
  <button role="tab" aria-selected={!videos && !timeline} onclick={() => { setPref("galleryKind", "image"); setPref("photosBy", "albums"); }}>Albums</button>
  <button role="tab" aria-selected={!videos && timeline} onclick={() => { setPref("galleryKind", "image"); setPref("photosBy", "timeline"); }}>Timeline</button>
  <button role="tab" aria-selected={videos} onclick={() => setPref("galleryKind", "video")}>Videos</button>
</div>
<div class:bleed={timeline} bind:clientWidth={width}>
  {#if error?.offline}
    <Empty glyph="drive" title="The drive isn't connected" text="Your photos are safe on it. Check its USB cable and power." />
  {:else if error}
    <Empty glyph="info" title="Can't load this" text={error.message}><button class="pill" onclick={refresh}>Try again</button></Empty>
  {:else if entries && !entries.length}
    <Empty glyph={videos ? "video" : "image"} title={videos ? "No videos yet" : "No photos yet"} text={videos ? "Videos you upload or back up from your phone appear here. Films and series are in Media." : "Photos you upload or back up from your phone appear here."} />
  {:else if entries && !timeline}
    {#key "albums"}
      <VirtualRows rows={albumRows} entrance={true}>
        {#snippet row(item)}
          <div class="fcards" style:gap="{item.gap}px" style:grid-template-columns="repeat({item.cols}, {item.cw}px)">
            {#each item.items as a (a.path)}<FolderCard entry={a} tall special={() => openAlbum(a)} />{/each}
          </div>
        {/snippet}
      </VirtualRows>
    {/key}
  {:else if entries}
    <VirtualRows {rows} entrance={true}>
      {#snippet row(item)}
        {#if item.kind === "head"}
          <div class="section-head" style:padding-inline={width < 720 ? "18px" : "0"}>
            <span>{item.shown}</span><b>{item.count}</b><i></i>
          </div>
        {:else}
          <div class="tiles" style:gap="{item.gap}px" style:grid-template-columns="repeat({item.cols}, {item.size}px)" style:grid-auto-rows="{item.size}px">
            {#each item.items as e (e.path)}<Tile entry={e} media={item.all} />{/each}
          </div>
        {/if}
      {/snippet}
    </VirtualRows>
  {/if}
</div>
