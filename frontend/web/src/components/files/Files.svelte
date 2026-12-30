<script>
  import Skeleton from "../common/Skeleton.svelte";
  import SettingsButton from "../common/SettingsButton.svelte";
  import { onMount, tick } from "svelte";
  import Icon from "../common/Icon.svelte";
  import Empty from "../common/Empty.svelte";
  import FileRow from "./FileRow.svelte";
  import Tile from "./Tile.svelte";
  import VirtualRows from "../common/VirtualRows.svelte";
  import { baseOf, bytes, listURL, load, parentOf, peek, prefetch, ui } from "../../helpers/state.svelte.js";
  import { addMenu } from "../../helpers/state.svelte.js";
  import FolderCard from "./FolderCard.svelte";
  import { uploads } from "../../helpers/state.svelte.js";
  import { folderHash, goUp, navigate, openLayer, route, savedScroll } from "../../helpers/state.svelte.js";
  import { prefs, setPref, sorted } from "../../helpers/state.svelte.js";
  import { setOrder } from "../../helpers/state.svelte.js";
  import { loadMarks } from "../../helpers/state.svelte.js";

  const path = route.path;
  let raw = $state(null);
  // A folder someone shared with the owner sits in their hidden space: shown from the share down, never the way there.
  let share = $state(null);
  const inShare = $derived(share && (path === share.root || path.startsWith(share.root + "/")));
  const shown = $derived(inShare ? [share.name, ...path.slice(share.root.length).split("/").filter(Boolean)] : path ? path.split("/") : []);
  const crumbPath = (i) => (inShare ? [share.root, ...shown.slice(1, i + 1)].join("/") : shown.slice(0, i + 1).join("/"));
  const title = $derived(shown.length ? shown[shown.length - 1] : "Files");
  let stats = $state(null);
  let health = $state(null);
  let starred = $state([]);
  const starCard = $derived(!path && starred.length ? { name: "Starred", path: "\u0000starred", starredCard: true, dir: true, kind: "dir", mtime: 0, count: starred.length, covers: starred.filter((e) => e.kind === "image").slice(0, 4).map((e) => e.path) } : null);
  const usedPct = $derived(stats?.total ? ((stats.total - stats.free) / stats.total) * 100 : 0);
  let error = $state(null);
  let stale = $state(false);
  let spinner = $state(false);
  let restored = false;
  let width = $state(0);

  const entries = $derived(raw ? sorted(raw) : null);
  const dirs = $derived((entries || []).filter((e) => e.dir));
  const media = $derived((entries || []).filter((e) => e.kind === "image" || e.kind === "video"));
  const others = $derived((entries || []).filter((e) => !e.dir && e.kind !== "image" && e.kind !== "video"));
  // Your choice applies everywhere and is remembered. Grid is the starting point.
  const view = $derived(prefs.view || "grid");

  $effect(() => {
    // Selection ranges follow what's on screen, in that order.
    if (entries) setOrder(view === "grid" ? [...dirs, ...media, ...others] : entries);
  });

  const rows = $derived.by(() => {
    if (!entries) return [];
    const out = [];
    const w = width || 360;
    if (view !== "grid") {
      if (starCard) out.push({ key: "starred", h: 62, kind: "starred" });
      for (const e of entries) out.push({ key: e.path, h: 62, kind: "row", entry: e });
      return out;
    }
    const pad = w < 720 ? 18 : 0;
    const inner = w - pad * 2;
    const groups = [dirs.length, media.length, others.length].filter(Boolean).length;
    const head = (id, label, n) => { if (groups > 1) out.push({ key: "h" + id, h: 40, kind: "head", label, n, pad }); };
    const cardList = starCard ? [starCard, ...dirs] : dirs;
    if (cardList.length) {
      head("d", "Folders", dirs.length);
      const cols = w < 720 ? 2 : Math.max(3, Math.floor(inner / 240));
      const gap = 10;
      const cw = Math.floor((inner - gap * (cols - 1)) / cols);
      const ch = Math.round(cw * 0.75) + 10 + 50 + gap; // 4:3 cover, its stacked edges, name and count
      for (let i = 0; i < cardList.length; i += cols) out.push({ key: "c" + cardList[i].path, h: ch, kind: "cards", items: cardList.slice(i, i + cols), cols, cw, gap, pad });
    }
    const tiles = (id, label, list) => {
      if (!list.length) return;
      if (out.length) out.push({ key: "s" + id, h: 12, kind: "space" });
      head(id, label, list.length);
      const cols = w < 720 ? Math.max(3, Math.floor(w / 112)) : Math.floor(w / 168);
      const gap = 2;
      const tw = Math.floor((w - gap * (cols - 1)) / cols);
      for (let i = 0; i < list.length; i += cols) out.push({ key: "g" + list[i].path, h: tw + gap, kind: "tiles", items: list.slice(i, i + cols), cols, gap, size: tw });
    };
    tiles("m", "Media", media);
    tiles("f", "Files", others);
    return out;
  });

  async function restore() {
    if (restored) return;
    restored = true;
    await tick();
    window.scrollTo(0, savedScroll());
  }

  async function refresh() {
    try {
      await load(listURL(path), (data, cached) => {
        raw = data.entries;
        share = data.share || null;
        error = null;
        spinner = false;
        restore();
        if (!cached) queueMicrotask(warmChildren);
      });
      stale = false;
    } catch (err) {
      spinner = false;
      if (err.status === 404) {
        navigate("#/files/", { replace: true, from: null });
        return;
      }
      if (raw) stale = true; else error = err;
    }
    restore();
  }

  function warmChildren() {
    const next = (raw || []).filter((e) => e.dir).slice(0, 6);
    const idle = window.requestIdleCallback || ((fn) => setTimeout(fn, 200));
    idle(() => next.forEach((d) => prefetch(listURL(d.path))));
  }

  let lastPatches = ui.patches;
  $effect(() => {
    if (ui.patches !== lastPatches) {
      lastPatches = ui.patches;
      const now = peek(listURL(path));
      if (now) raw = now.entries;
    }
  });

  $effect(() => { ui.version; loadMarks(); });
  let lastVersion = ui.version;
  let lastUploads = uploads.version;
  $effect(() => {
    if (ui.version !== lastVersion || uploads.version !== lastUploads) {
      lastVersion = ui.version;
      lastUploads = uploads.version;
      refresh();
    }
  });

  refresh();
  // Read before the first paint, so saved values are there at once and nothing shifts.
  if (!path) {
    load("api/stats", (d) => (stats = d)).catch(() => {});
    load("api/stars", (d) => (starred = d.entries)).catch(() => {});
  }
  // The drive's health is the owner's to see, so it waits until it's known who's signed in.
  $effect(() => {
    if (!path && ui.me && ui.me.role !== "member") load("api/health", (d) => (health = d.health)).catch(() => {});
  });

  onMount(() => {
    const t = setTimeout(() => { if (!raw && !error) spinner = true; }, 250);
    return () => clearTimeout(t);
  });


  function viewMenu() {
    const tick = (on) => (on ? "check" : "blank");
    openLayer("sheet", {
      title: "View",
      keepOpen: true,
      items: [
        { icon: tick(view === "list"), label: "List", run: () => setPref("view", "list") },
        { icon: tick(view === "grid"), label: "Grid", run: () => setPref("view", "grid") },
        { icon: tick(prefs.sort === "name"), label: "Name", run: () => { setPref("sort", "name"); setPref("desc", false); } },
        { icon: tick(prefs.sort === "date"), label: "Newest first", run: () => { setPref("sort", "date"); setPref("desc", true); } },
        { icon: tick(prefs.sort === "size"), label: "Largest first", run: () => { setPref("sort", "size"); setPref("desc", true); } },
      ],
    });
  }
</script>

<header class="top">
  {#if path && inShare && path === share.root}<button class="square" aria-label="Back to Shared" onclick={() => navigate("#/shared")}><Icon name="back" /></button>
  {:else if path}<button class="square" aria-label="Back to {inShare ? shown[shown.length - 2] : parentOf(path) ? baseOf(parentOf(path)) : 'Files'}" onclick={goUp}><Icon name="back" /></button>{/if}
  <div class="top-title">
    <h1>{title}</h1>
    {#if path}
      <nav class="crumbs" aria-label="Path">
        {#if inShare}<button onclick={() => navigate("#/shared")}>Shared</button>{:else}<button onclick={() => navigate("#/files/")}>Root</button>{/if}
        {#each shown.slice(0, -1) as name, i (i)}
          <span>/</span><button onclick={() => navigate(folderHash(crumbPath(i)))}>{name}</button>
        {/each}
      </nav>
    {:else}
      {#if ui.me?.role === "member"}
        <span class="readout">{bytes(ui.me.used)} used{ui.me.quota ? ` of ${bytes(ui.me.quota)}` : ""}</span>
      {:else}
      <button class="readout" aria-label="Open NAS status" onclick={() => navigate("#/nas")}>
        {stats ? `${bytes(stats.free)} free` : ""}{health ? ` · ${health.alerts?.length ? `${health.alerts.length} alert${health.alerts.length === 1 ? "" : "s"}` : "NAS all good"}` : ""}
      </button>
      {/if}
    {/if}
  </div>
  {#if path}
    <div class="glass-group">
      <button aria-label="Search" onclick={() => navigate("#/search/")}><Icon name="search" /></button>
      <button aria-label="View and sort" onclick={viewMenu}><Icon name={view === "grid" ? "grid" : "list"} /></button>
    </div>
  {/if}
  <button class="square primary" aria-label="Add" onclick={() => addMenu(path)}><Icon name="plus" /></button>
  {#if !path}<SettingsButton />{/if}
</header>
{#if !path && stats && ui.me?.role !== "member"}
  <div class="hairmeter" role="img" aria-label="{usedPct.toFixed(1)}% of storage used"><i style:width="{Math.max(usedPct, 0.6)}%"></i></div>
{/if}
{#if !path}
  <!-- Search, with the view and the trash beside it: the header keeps only + and you. -->
  <div class="search-row">
    <button class="searchbar as-link" onclick={() => navigate("#/search/")}><Icon name="search" /><span>Search everything</span></button>
    <div class="glass-group">
      <button aria-label="View and sort" onclick={viewMenu}><Icon name={view === "grid" ? "grid" : "list"} /></button>
      <button aria-label="Trash" onclick={() => navigate("#/trash")}><Icon name="trash" /></button>
    </div>
  </div>
{/if}

{#if stale}
  <div class="banner" role="status"><Icon name="info" />Can't reach the NAS right now. This is the last list seen.</div>
{/if}

<div bind:clientWidth={width} class="bleed-any" class:bleed={view === "grid"}>
  {#if error?.offline}
    <Empty glyph="drive" title="The drive isn't connected" text="Your files are safe on it. Check its USB cable and power.">
      <button class="pill" onclick={() => navigate("#/nas")}>See NAS status</button>
    </Empty>
  {:else if error}
    <Empty glyph="info" title="Can't load this" text={error.message}>
      <button class="pill" onclick={() => { error = null; spinner = true; refresh(); }}>Try again</button>
    </Empty>
  {:else if entries && !entries.length}
    <Empty glyph="folder" title="This folder is empty" text="Tap + to upload something." />
  {:else if entries}
    <VirtualRows {rows} entrance={!route.pop}>
      {#snippet row(item)}
        {#if item.kind === "starred"}
          <div class="row"><button class="row-open" onclick={() => navigate("#/starred")}><span class="row-thumb lit"><Icon name="star-on" /></span><span class="row-text"><span class="row-name">Starred</span><span class="row-meta">{starred.length} {starred.length === 1 ? "item" : "items"}</span></span></button></div>
        {:else if item.kind === "row"}
          <FileRow entry={item.entry} {media} />
        {:else if item.kind === "head"}
          <div class="section-head" style:padding-inline="{item.pad}px"><span>{item.label}</span><b>{item.n}</b><i></i></div>
        {:else if item.kind === "cards"}
          <div class="fcards" style:gap="{item.gap}px" style:padding-inline="{item.pad}px" style:grid-template-columns="repeat({item.cols}, {item.cw}px)">
            {#each item.items as e (e.path)}<FolderCard entry={e} special={e === starCard ? () => navigate("#/starred") : null} />{/each}
          </div>
        {:else if item.kind === "tiles"}
          <div class="tiles" style:gap="{item.gap}px" style:grid-template-columns="repeat({item.cols}, {item.size}px)" style:grid-auto-rows="{item.size}px">
            {#each item.items as e (e.path)}<Tile entry={e} {media} />{/each}
          </div>
        {/if}
      {/snippet}
    </VirtualRows>
  {:else if spinner}
    <div class="sk-pad"><Skeleton kind="cards" /></div>
  {/if}
</div>
