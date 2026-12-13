<script>
  // Files, Shared and Gallery on a TV: big tiles across the screen, driven by the remote. Folders show their photos;
  // photos and videos their pictures; anything else a large icon. OK opens a folder, shows a photo full screen (left
  // and right through the rest, OK for a slideshow) or plays a video in the app's player. Back goes up a folder, out
  // of the viewer, and from the top to the menu (the shell's). Up from the first row reaches the menu (onEdge).
  import { onMount, tick, untrack } from "svelte";
  import Icon from "../common/Icon.svelte";
  import { bytes, get, listURL, thumbURL } from "../../helpers/data.svelte.js";
  import { inApp, playInApp } from "../../helpers/app.js";

  let { mode = "files", active = true, onEdge = () => {} } = $props();

  const COLS = mode === "gallery" ? 6 : 5;
  let stack = $state([]); // folders opened, from the top: { path, name }
  let items = $state(null);
  let at = $state(0);
  let viewing = $state(-1); // a photo shown full screen: its place among the pictures here
  let slideshow = $state(false);
  let gridEl = $state();

  const here = $derived(stack.at(-1));
  const pictures = $derived((items || []).map((e, i) => ({ e, i })).filter((x) => x.e.kind === "image"));
  const title = $derived(here?.name || { files: "Files", shared: "Shared", gallery: "Photos" }[mode]);

  async function load() {
    items = null;
    at = 0;
    try {
      if (here) {
        const d = await get(listURL(here.path));
        items = (d.entries || []).sort((a, b) => (b.dir - a.dir) || a.name.localeCompare(b.name));
      } else if (mode === "gallery") {
        const d = await get("api/photos");
        items = (d.entries || []).sort((a, b) => (b.taken || b.mtime) - (a.taken || a.mtime));
      } else if (mode === "shared") {
        const d = await get("api/shares");
        items = [...(d.withMe || []), ...(d.byMe || [])].map((s) => ({ name: s.name, path: s.path, dir: !s.file, kind: s.file ? "file" : "dir", by: s.by, mine: s.mine }));
      } else {
        const d = await get(listURL(""));
        items = (d.entries || []).sort((a, b) => (b.dir - a.dir) || a.name.localeCompare(b.name));
      }
    } catch {
      items = [];
    }
  }

  function open(e) {
    if (e.dir) {
      stack = [...stack, { path: e.path, name: e.name }];
      load();
    } else if (e.kind === "image") {
      viewing = pictures.findIndex((x) => x.e === e);
      slideshow = false;
    } else if (e.kind === "video" || e.kind === "audio") {
      if (inApp) playInApp({ path: e.path, name: e.name, title: e.name.replace(/\.[^.]+$/, "") });
    } else {
      info = e;
    }
  }
  let info = $state(null); // a file the TV can't show: what it is

  // ---- The remote ----
  function onKey(ev) {
    if (!active) return;
    const k = ev.key;
    if (!["ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight", "Enter", " "].includes(k)) return;
    ev.preventDefault();
    ev.stopImmediatePropagation();
    if (info) { info = null; return; }
    if (viewing >= 0) {
      if (k === "ArrowLeft") viewing = (viewing - 1 + pictures.length) % pictures.length;
      else if (k === "ArrowRight") viewing = (viewing + 1) % pictures.length;
      else if (k === "Enter" || k === " ") slideshow = !slideshow;
      return;
    }
    const n = items?.length || 0;
    if (!n) { if (k === "ArrowUp") onEdge(); return; }
    if (k === "ArrowLeft") at = Math.max(0, at - 1);
    else if (k === "ArrowRight") at = Math.min(n - 1, at + 1);
    else if (k === "ArrowDown") at = Math.min(n - 1, at + COLS);
    else if (k === "ArrowUp") { if (at < COLS) onEdge(); else at -= COLS; }
    else open(items[at]);
    reveal();
  }
  async function reveal() {
    await tick();
    gridEl?.querySelector(".tb-focus")?.scrollIntoView({ block: "center", behavior: "instant" });
  }

  // Back: out of the viewer or the file's card; up a folder; at the top it's the menu's (says whether it did something).
  export function back() {
    if (info) { info = null; return true; }
    if (viewing >= 0) { viewing = -1; slideshow = false; return true; }
    if (stack.length) { stack = stack.slice(0, -1); load(); return true; }
    return false;
  }

  // The slideshow: a photo every six seconds.
  $effect(() => {
    if (!slideshow || viewing < 0) return;
    const t = setInterval(() => (viewing = (viewing + 1) % pictures.length), 6000);
    return () => clearInterval(t);
  });

  // A different section: from its top. (Only the section is watched: opening a folder mustn't bring this back round.)
  $effect(() => { mode; untrack(() => { stack = []; viewing = -1; load(); }); });

  onMount(() => {
    window.addEventListener("keydown", onKey, true);
    return () => window.removeEventListener("keydown", onKey, true);
  });

  const glyph = (e) => (e.dir ? "folder" : { image: "image", video: "video", audio: "audio", pdf: "pdf", text: "text" }[e.kind] || "file");
  const when = (e) => new Date((e.taken || e.mtime) * 1000).toLocaleDateString(undefined, { day: "numeric", month: "long", year: "numeric" });
</script>

<div class="tb" class:active>
  <header class="tb-head">
    <h1>{title}</h1>
    {#if stack.length}<p>{stack.map((s) => s.name).join("  ›  ")}</p>{:else if items}<p>{items.length} {mode === "gallery" ? "photos and videos" : items.length === 1 ? "item" : "items"}</p>{/if}
  </header>

  <div class="tb-grid" class:gallery={mode === "gallery"} style:--cols={COLS} bind:this={gridEl}>
    {#if items && !items.length}
      <p class="tb-empty">{mode === "shared" ? "Nothing is shared with you yet." : "Nothing here yet."}</p>
    {/if}
    {#each items || [] as e, i (e.path)}
      <div class="tb-tile" class:tb-focus={i === at}>
        <div class="tb-pic">
          {#if e.dir && e.covers?.length}
            <div class="tb-mosaic n{Math.min(e.covers.length, 4)}">{#each e.covers.slice(0, 4) as c (c)}<img src={thumbURL(c, e.mtime)} alt="" loading="lazy" />{/each}</div>
          {:else if (e.kind === "image" || e.kind === "video") && !e.dir}
            <img class="tb-thumb" src={thumbURL(e.path, e.mtime)} alt="" loading="lazy" />
            {#if e.kind === "video"}<span class="tb-play"><Icon name="play" /></span>{/if}
          {:else}
            <span class="tb-glyph"><Icon name={glyph(e)} /></span>
          {/if}
        </div>
        {#if mode !== "gallery"}
          <b>{e.name}</b>
          <small>{e.dir ? (e.by && !e.mine ? `From ${e.by}` : e.count ? `${e.count} ${e.count === 1 ? "item" : "items"}` : "Folder") : bytes(e.size)}</small>
        {/if}
      </div>
    {/each}
  </div>

  {#if viewing >= 0 && pictures[viewing]}
    {@const p = pictures[viewing].e}
    <div class="tb-viewer">
      <img src={thumbURL(p.path, p.mtime, "l")} alt={p.name} />
      <div class="tb-caption"><b>{p.name}</b><span>{when(p)} · {viewing + 1} of {pictures.length}{slideshow ? " · Slideshow" : ""}</span></div>
      <div class="tb-hint">◀ ▶ to move · OK {slideshow ? "to stop the slideshow" : "for a slideshow"} · Back to close</div>
    </div>
  {/if}

  {#if info}
    <div class="tb-info">
      <span class="tb-glyph big"><Icon name={glyph(info)} /></span>
      <h2>{info.name}</h2>
      <p>{bytes(info.size)} · {when(info)}</p>
      <p class="dim">This kind of file opens on your phone or computer.</p>
    </div>
  {/if}
</div>

<style>
  .tb { position: fixed; inset: var(--bar, 11vh) 0 0 0; overflow: hidden; color: #fff; font-family: var(--sans); background: #000; }
  .tb-head { padding: 1.5vh var(--tv-x) 1.5vh; }
  .tb-head h1 { margin: 0; font-size: var(--tv-h1); font-weight: 800; letter-spacing: -.02em; }
  .tb-head p { margin: .8vh 0 0; font-size: var(--tv-small); color: rgba(255, 255, 255, .65); }
  .tb-grid { position: absolute; inset: 13vh 0 0 0; overflow: hidden; display: grid; grid-template-columns: repeat(var(--cols), 1fr); gap: 3.2vh 1.4vw; align-content: start;
    padding: 2vh var(--tv-x) 10vh;
    -webkit-mask-image: linear-gradient(transparent, #000 3vh); mask-image: linear-gradient(transparent, #000 3vh); }
  .tb-empty { grid-column: 1 / -1; font-size: var(--tv-body); color: rgba(255, 255, 255, .6); }
  .tb-tile { min-width: 0; transition: transform var(--tv-quick) var(--tv-ease); }
  .tb-pic { position: relative; aspect-ratio: 4 / 3; border-radius: .9vw; overflow: hidden; background: rgba(255, 255, 255, .07); display: grid; place-items: center; transition: box-shadow var(--tv-quick); }
  .gallery .tb-pic { aspect-ratio: 1; border-radius: .6vw; }
  .tb-thumb, .tb-mosaic img { width: 100%; height: 100%; object-fit: cover; display: block; }
  .tb-mosaic { position: absolute; inset: 0; display: grid; gap: 2px; }
  .tb-mosaic.n2 { grid-template-columns: 1fr 1fr; }
  .tb-mosaic.n3, .tb-mosaic.n4 { grid-template-columns: 1fr 1fr; grid-template-rows: 1fr 1fr; }
  .tb-mosaic.n3 img:first-child { grid-row: span 2; }
  .tb-glyph { display: grid; place-items: center; color: rgba(255, 255, 255, .8); }
  .tb-glyph :global(svg) { width: 4.2vw; height: 4.2vw; stroke-width: 1.3; }
  .tb-play { position: absolute; inset: 0; display: grid; place-items: center; }
  .tb-play :global(svg) { width: 3vw; height: 3vw; padding: .8vw; border-radius: 50%; background: rgba(0, 0, 0, .45); }
  .tb-tile b { display: block; margin-top: 1.3vh; font-size: var(--tv-body); font-weight: 600; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .tb-tile small { display: block; margin-top: .4vh; font-size: var(--tv-small); color: rgba(255, 255, 255, .6); }
  .active .tb-tile.tb-focus { transform: scale(var(--tv-grow)); position: relative; z-index: 1; }
  .active .tb-tile.tb-focus .tb-pic { box-shadow: var(--tv-ring), var(--tv-lift); }
  .tb-viewer { position: fixed; inset: 0; z-index: 95; background: #000; display: grid; place-items: center; }
  .tb-viewer img { max-width: 100%; max-height: 100%; object-fit: contain; }
  .tb-caption { position: absolute; left: var(--tv-x); bottom: 5vh; display: grid; gap: .5vh; text-shadow: 0 .2vh 1.5vh rgba(0, 0, 0, .9); }
  .tb-caption b { font-size: var(--tv-h2); }
  .tb-caption span { font-size: var(--tv-small); color: rgba(255, 255, 255, .8); }
  .tb-hint { position: absolute; right: var(--tv-x); bottom: 5vh; font-size: var(--tv-label); color: rgba(255, 255, 255, .55); }
  .tb-info { position: fixed; inset: 0; z-index: 95; background: rgba(0, 0, 0, .88); display: grid; place-content: center; justify-items: center; text-align: center; gap: 1vh; }
  .tb-glyph.big :global(svg) { width: 7vw; height: 7vw; }
  .tb-info h2 { margin: 1vh 0 0; font-size: 2vw; }
  .tb-info p { margin: 0; font-size: var(--tv-body); }
  .tb-info .dim { color: rgba(255, 255, 255, .6); }
</style>
