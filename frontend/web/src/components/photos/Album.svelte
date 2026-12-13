<script>
  // One album: the photos and videos in one folder, newest first.
  import { tick } from "svelte";
  import Icon from "../common/Icon.svelte";
  import Empty from "../common/Empty.svelte";
  import Tile from "../files/Tile.svelte";
  import VirtualRows from "../common/VirtualRows.svelte";
  import { load, parentOf, ui } from "../../helpers/data.svelte.js";
  import { folderHash, goBack, navigate, route, savedScroll } from "../../helpers/router.svelte.js";
  import { setOrder } from "../../helpers/select.svelte.js";

  const dir = route.path;
  const parts = dir.split("/").filter(Boolean);
  const name = parts.length > 1 ? parts.slice(1).join(" · ") : parts[0] || "Files";
  let all = $state(null);
  let width = $state(0);
  let restored = false;
  const items = $derived((all || []).filter((e) => parentOf(e.path) === dir));
  $effect(() => { if (all) setOrder(items); });

  const rows = $derived.by(() => {
    const w = width || 360;
    const cols = w < 720 ? Math.max(3, Math.floor(w / 112)) : Math.floor(w / 168);
    const gap = 2, size = Math.floor((w - gap * (cols - 1)) / cols);
    const out = [];
    for (let i = 0; i < items.length; i += cols) out.push({ key: items[i].path, h: size + gap, items: items.slice(i, i + cols), cols, gap, size });
    return out;
  });

  const refresh = () => load("api/photos", (d) => {
    all = d.entries;
    if (!restored) { restored = true; tick().then(() => window.scrollTo(0, savedScroll())); }
  }).catch(() => {});
  let last = ui.version;
  $effect(() => { if (ui.version !== last) { last = ui.version; refresh(); } });
  refresh();

  const dates = $derived.by(() => {
    if (!items.length) return "";
    const t = items.map((e) => e.taken || e.mtime);
    const f = (x) => new Date(x * 1000).toLocaleDateString(undefined, { timeZone: "UTC", month: "short", year: "numeric" });
    const a = f(Math.min(...t)), b = f(Math.max(...t));
    return a === b ? a : `${a} – ${b}`;
  });
</script>

<header class="top">
  <button class="square" aria-label="Back to albums" onclick={goBack}><Icon name="back" /></button>
  <div class="top-title">
    <h1>{name}</h1>
    <span class="readout">{#if all}{items.length} {items.length === 1 ? "item" : "items"}{dates ? ` · ${dates}` : ""}{/if}</span>
  </div>
  <button class="square" aria-label="Open the folder" onclick={() => navigate(folderHash(dir))}><Icon name="folder" /></button>
</header>
<div class="bleed" bind:clientWidth={width}>
  {#if all && !items.length}
    <Empty glyph="image" title="This album is empty" text="" />
  {:else if all}
    <VirtualRows {rows} entrance={true}>
      {#snippet row(item)}
        <div class="tiles" style:gap="{item.gap}px" style:grid-template-columns="repeat({item.cols}, {item.size}px)" style:grid-auto-rows="{item.size}px">
          {#each item.items as e (e.path)}<Tile entry={e} media={items} />{/each}
        </div>
      {/snippet}
    </VirtualRows>
  {:else}
    <div class="loading"><div class="spinner" role="status" aria-label="Loading"></div></div>
  {/if}
</div>
