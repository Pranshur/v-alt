<script>
  // Photos on a TV, as Apple TV's Photos: a wall of albums (each folder of photos, in the NAS's own order; or, by
  // date, this day in earlier years and each month), every album a cover of three of its photos with its name and
  // count under it. OK opens an album: its photos as a grid. OK on a photo shows it full screen (left and right through
  // the album, OK for a slideshow that drifts slowly over each). Over the wall, Slideshow, Shuffle and the view.
  // The album or photo in focus tints the whole screen, softly. Back: the photo, then the album, then the menu.
  import { onMount } from "svelte";
  import { fade, fly } from "svelte/transition";
  import { cubicOut } from "svelte/easing";
  import Icon from "../common/Icon.svelte";
  import { get, parentOf, thumbURL } from "../../helpers/state.svelte.js";

  let { active = true, onEdge = () => {} } = $props();

  let all = $state(null); // newest first
  let byAlbum = $state(localStorage.getItem("valt-tv-photos") !== "date");
  let album = $state(null); // the album open, or null for the wall
  let at = $state(-1); // where the remote is: -1 the buttons, else a place in the grid
  let btn = $state(0);
  let wallAt = 0; // the wall's place, for coming back out of an album
  let viewing = $state(null); // { list, i, show }

  const albumName = (dir) => { const p = dir.split("/").filter(Boolean); return p.length > 1 ? p.slice(1).join(" · ") : p[0] || "Photos"; };
  const when = (e) => new Date((e.taken || e.mtime) * 1000);
  const dateLine = (e) => when(e).toLocaleDateString(undefined, { weekday: "long", day: "numeric", month: "long", year: "numeric" });
  const span = (items) => {
    if (!items.length) return "";
    const a = when(items[0]), b = when(items.at(-1));
    const f = (d) => d.toLocaleDateString(undefined, { month: "short", year: "numeric" });
    return f(a) === f(b) ? f(a) : `${f(a)} – ${f(b)}`;
  };

  const albums = $derived.by(() => {
    if (!all) return [];
    if (byAlbum) {
      const m = new Map();
      for (const e of all) { const d = parentOf(e.path); if (!m.has(d)) m.set(d, []); m.get(d).push(e); }
      return [...m].sort((a, b) => a[0].localeCompare(b[0], undefined, { numeric: true, sensitivity: "base" }))
        .map(([dir, items]) => ({ name: albumName(dir), key: dir, items: items.toSorted((a, b) => (a.taken || a.mtime) - (b.taken || b.mtime)) }));
    }
    const out = [];
    const now = new Date();
    const today = all.filter((e) => { const d = when(e); return d.getDate() === now.getDate() && d.getMonth() === now.getMonth() && d.getFullYear() < now.getFullYear(); });
    if (today.length) out.push({ name: "On this day", key: "today", items: today });
    const months = new Map();
    for (const e of all) {
      const d = when(e);
      const k = d.getFullYear() * 12 + d.getMonth();
      if (!months.has(k)) months.set(k, { name: d.toLocaleDateString(undefined, { month: "long", year: "numeric" }), key: "m" + k, items: [] });
      months.get(k).items.push(e);
    }
    return [...out, ...months.values()];
  });
  // An album's cover: its first photo, with edges stacked behind when it holds more (as on the phone).
  // A photo fades in once it's there (at once if it already was).
  const fadeIn = (img) => { const on = () => img.classList.add("in"); if (img.complete && img.naturalWidth) on(); else img.addEventListener("load", on, { once: true }); };
  const cover = (items) => (items.length < 3 ? [items[0]] : [items[0], items[Math.floor(items.length / 2)], items.at(-1)]);

  // The grid: albums four across; an album's photos six across.
  const COLS = $derived(album ? 6 : 4);
  const cells = $derived(album ? album.items : albums);
  const focused = $derived(at >= 0 ? cells[at] : null);
  const tint = $derived(album ? (focused || album.items[0]) : focused ? focused.items[0] : albums[0]?.items[0]);
  let shownTint = $state(null);
  let rest;
  $effect(() => { const f = tint; clearTimeout(rest); rest = setTimeout(() => (shownTint = f), shownTint ? 260 : 0); });
  // The grid slides up a row at a time to keep the remote's row on screen.
  const rowAt = $derived(Math.max(0, Math.floor(Math.max(0, at) / COLS) - (album ? 1 : 0)));
  const STEP = $derived(album ? 12.2 : 22.6); // a row of the grid, in screen widths

  async function load() {
    try {
      const d = await get("api/photos");
      all = (d.entries || []).filter((e) => e.kind === "image").sort((a, b) => (b.taken || b.mtime) - (a.taken || a.mtime));
    } catch { all = []; }
  }
  function flip() {
    byAlbum = !byAlbum;
    localStorage.setItem("valt-tv-photos", byAlbum ? "album" : "date");
    at = -1;
  }
  const pool = $derived(album ? album.items : all || []);
  function slideshow(shuffle) {
    if (!pool.length) return;
    viewing = { list: shuffle ? [...pool].sort(() => Math.random() - 0.5) : pool, i: 0, show: true };
  }
  $effect(() => {
    if (!viewing?.show) return;
    const t = setInterval(() => { viewing.i = (viewing.i + 1) % viewing.list.length; }, 7000);
    return () => clearInterval(t);
  });
  // The caption over a photo shows for a few seconds, then leaves the photo alone.
  let caption = $state(true);
  let capTimer;
  $effect(() => { viewing?.i; viewing?.show; caption = true; clearTimeout(capTimer); capTimer = setTimeout(() => (caption = false), 3500); });

  const buttons = $derived(album ? ["Slideshow", "Shuffle"] : ["Slideshow", "Shuffle", byAlbum ? "By date" : "By album"]);
  function onKey(ev) {
    const k = ev.key;
    if (!active || !["ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight", "Enter", " "].includes(k)) return;
    ev.preventDefault();
    ev.stopImmediatePropagation();
    if (viewing) {
      const n = viewing.list.length;
      if (k === "ArrowLeft") { viewing.i = (viewing.i - 1 + n) % n; viewing.show = false; }
      else if (k === "ArrowRight") { viewing.i = (viewing.i + 1) % n; viewing.show = false; }
      else if (k === "Enter" || k === " ") viewing.show = !viewing.show;
      else caption = true;
      return;
    }
    const n = cells.length;
    if (at < 0) {
      if (k === "ArrowUp") onEdge();
      else if (k === "ArrowLeft") btn = Math.max(0, btn - 1);
      else if (k === "ArrowRight") btn = Math.min(buttons.length - 1, btn + 1);
      else if (k === "ArrowDown") { if (n) at = 0; }
      else if (btn === 2) flip();
      else slideshow(btn === 1);
      return;
    }
    const c = at % COLS;
    if (k === "ArrowLeft") { if (c > 0) at--; }
    else if (k === "ArrowRight") { if (c < COLS - 1 && at < n - 1) at++; }
    else if (k === "ArrowUp") { if (at < COLS) at = -1; else at -= COLS; }
    else if (k === "ArrowDown") { if (at + COLS < n) at += COLS; else if (Math.floor(at / COLS) < Math.floor((n - 1) / COLS)) at = n - 1; }
    else if (album) viewing = { list: album.items, i: at, show: false };
    else { wallAt = at; album = cells[at]; at = 0; btn = 0; }
  }
  export function back() {
    if (viewing) { viewing = null; return true; }
    if (album) { album = null; at = wallAt; btn = 0; return true; }
    return false;
  }

  onMount(() => {
    load();
    window.addEventListener("keydown", onKey, true);
    return () => window.removeEventListener("keydown", onKey, true);
  });
</script>

<div class="tp" class:active>
  {#key shownTint?.path}
    <div class="tp-tint" style:background-image={shownTint ? `url("${thumbURL(shownTint.path, shownTint.mtime)}")` : "none"} transition:fade={{ duration: 600 }}></div>
  {/key}
  <div class="tp-shade"></div>

  {#key album?.key || "wall"}
  <div class="tp-page" in:fly={{ y: 24, duration: 360, easing: cubicOut }}>
    <header class="tp-head">
      <div>
        <h1>{album ? album.name : byAlbum ? "Albums" : "By date"}</h1>
        <p class="tp-meta">{album ? [`${album.items.length} ${album.items.length === 1 ? "photo" : "photos"}`, span(album.items)].filter(Boolean).join("  ·  ")
          : all ? (all.length ? `${albums.length} ${byAlbum ? (albums.length === 1 ? "album" : "albums") : albums.length === 1 ? "group" : "groups"}  ·  ${all.length} photos` : "No photos yet") : ""}</p>
      </div>
      {#if pool.length}
        <div class="tp-actions">
          {#each buttons as b, bi (b)}
            <span class="tp-btn" class:quiet={bi === 2} class:tv-focus={at < 0 && btn === bi}>{#if bi === 0}<Icon name="play" />{/if}{b}</span>
          {/each}
        </div>
      {/if}
    </header>

    <main class="tp-grid-wrap">
      <div class="tp-grid" class:photos={!!album} style:transform="translate3d(0, {-rowAt * STEP}vw, 0)">
        {#each cells as x, i (album ? x.path : x.key)}
          {@const r = Math.floor(i / COLS)}
          {#if r >= rowAt - 1 && r <= rowAt + (album ? 4 : 2)}
            {#if album}
              <div class="tp-photo tv-sheen" class:tv-focus={at === i} style:grid-row={r + 1} style:grid-column={(i % COLS) + 1}>
                <img src={thumbURL(x.path, x.mtime)} alt="" loading="lazy" />
              </div>
            {:else}
              {@const pics = cover(x.items)}
              <div class="tp-album" class:tv-focus={at === i} style:grid-row={r + 1} style:grid-column={(i % COLS) + 1}>
                <div class="tp-stack" class:one={x.items.length === 1}>
                  <div class="tp-cover tv-sheen"><img src={thumbURL(pics[0].path, pics[0].mtime)} alt="" loading="lazy" {@attach fadeIn} /></div>
                </div>
                <p class="tp-name">{x.name}</p>
                <p class="tp-count">{x.items.length} {x.items.length === 1 ? "photo" : "photos"}</p>
              </div>
            {/if}
          {/if}
        {/each}
      </div>
    </main>
  </div>
  {/key}
</div>

<!-- Over the menu: a photo is the whole screen. -->
{#if viewing}
  {@const p = viewing.list[viewing.i]}
  <div class="tp-viewer">
    {#key p.path}
      <img class:drift={viewing.show} class="d{viewing.i % 4}" src={thumbURL(p.path, p.mtime, "l")} alt={p.name} transition:fade={{ duration: 900 }} />
    {/key}
    <div class="tp-caption" class:gone={!caption}>
      <b>{byAlbum ? albumName(parentOf(p.path)) : dateLine(p)}</b>
      <span>{[byAlbum ? dateLine(p) : "", `${viewing.i + 1} of ${viewing.list.length}`, viewing.show ? "Slideshow" : ""].filter(Boolean).join("  ·  ")}</span>
    </div>
  </div>
{/if}

<style>
  .tp { position: fixed; inset: 0; overflow: hidden; color: #fff; font-family: var(--sans); background: #000; }
  /* The tint: the photo in focus, small and stretched over the whole screen, so it's only its colours, dimmed. */
  .tp-tint { position: absolute; inset: -10%; background: #000 center / cover no-repeat; filter: blur(30px) saturate(1.4); opacity: .5; transform: translateZ(0); }
  .tp-shade { position: absolute; inset: 0; background: linear-gradient(rgba(0, 0, 0, .35), rgba(0, 0, 0, .78) 40%, rgba(0, 0, 0, .92)); }
  .tp-page { position: absolute; inset: 0; }
  .tp-head { position: absolute; left: var(--tv-x); right: var(--tv-x); top: calc(var(--bar) + 4vh); display: flex; align-items: flex-end; justify-content: space-between; gap: 3vw; }
  h1 { margin: 0; font-size: 2.9vw; font-weight: 800; letter-spacing: -.035em; line-height: 1.05; }
  .tp-meta { margin: 1vh 0 0; font-size: var(--tv-small); font-weight: 500; color: rgba(255, 255, 255, .6); }
  .tp-actions { display: flex; gap: .9vw; padding-bottom: .4vh; }
  .tp-btn { display: inline-flex; align-items: center; gap: .6vw; height: 6.2vh; padding: 0 1.9vw; border-radius: 99vw; font-size: var(--tv-small); font-weight: 650;
    background: rgba(255, 255, 255, .14); transition: transform var(--tv-quick) var(--tv-ease), background .15s, color .15s, box-shadow var(--tv-quick); }
  .tp-btn.quiet { background: transparent; box-shadow: inset 0 0 0 1px rgba(255, 255, 255, .25); }
  .tp-btn :global(svg) { width: 1.2vw; height: 1.2vw; stroke-width: 2.4; }
  .active .tp-btn.tv-focus { background: #fff; color: #000; transform: scale(var(--tv-grow)); box-shadow: var(--tv-lift); }
  .tp-grid-wrap { position: absolute; left: 0; right: 0; top: 33vh; bottom: 0; overflow: hidden; padding: 1.4vh var(--tv-x) 0; }
  .tp-grid-wrap::after { content: ""; position: absolute; left: 0; right: 0; bottom: 0; height: 8vh; background: linear-gradient(rgba(0, 0, 0, 0), #000); pointer-events: none; z-index: 3; }
  .tp-grid { display: grid; grid-template-columns: repeat(4, 1fr); column-gap: 2vw; row-gap: 0; grid-auto-rows: 22.6vw; transition: transform .4s var(--tv-ease); }
  .tp-grid.photos { grid-template-columns: repeat(6, 1fr); column-gap: 1.2vw; grid-auto-rows: 12.2vw; }
  /* An album: its first photo as the cover, the rest as edges stacked behind it. */
  .tp-stack { position: relative; padding-top: 1.1vw; }
  .tp-stack:not(.one)::before, .tp-stack:not(.one)::after { content: ""; position: absolute; left: 7%; right: 7%; top: .55vw; height: 2vw; border-radius: .8vw .8vw 0 0; background: rgba(255, 255, 255, .1); transition: transform var(--tv-quick) var(--tv-ease); }
  .tp-stack:not(.one)::before { left: 14%; right: 14%; top: 0; background: rgba(255, 255, 255, .05); }
  .active .tp-album.tv-focus .tp-stack::after { transform: translate3d(0, -.5vw, 0); }
  .active .tp-album.tv-focus .tp-stack::before { transform: translate3d(0, -1vw, 0); }
  .tp-cover { position: relative; z-index: 1; aspect-ratio: 4 / 3; border-radius: 1vw; overflow: hidden; background: linear-gradient(160deg, #26262a, #161618);
    transition: transform var(--tv-quick) var(--tv-ease), box-shadow var(--tv-quick); }
  .tp-cover img { width: 100%; height: 100%; object-fit: cover; display: block; opacity: 0; transition: opacity .6s var(--tv-ease); }
  .tp-cover img:global(.in) { opacity: 1; } /* set by fadeIn, so Svelte can't see it in the markup */
  .active .tp-album.tv-focus .tp-cover { transform: scale(1.07); box-shadow: var(--tv-ring), var(--tv-lift); }
  .tp-name { margin: 2.2vh .2vw 0; font-size: var(--tv-body); font-weight: 700; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; color: rgba(255, 255, 255, .8); transition: transform var(--tv-quick) var(--tv-ease), color .2s; }
  .tp-count { margin: .4vh .2vw 0; font-size: var(--tv-small); color: rgba(255, 255, 255, .5); transition: transform var(--tv-quick) var(--tv-ease); }
  .active .tp-album.tv-focus .tp-name { color: #fff; transform: translate3d(0, .8vh, 0); }
  .active .tp-album.tv-focus .tp-count { transform: translate3d(0, .8vh, 0); }
  .tp-photo { aspect-ratio: 4 / 3; border-radius: .7vw; overflow: hidden; background: #1c1c1e; align-self: start; transition: transform var(--tv-quick) var(--tv-ease), box-shadow var(--tv-quick); }
  .tp-photo img { width: 100%; height: 100%; object-fit: cover; display: block; }
  .active .tp-photo.tv-focus { transform: scale(1.12); box-shadow: var(--tv-ring), var(--tv-lift); position: relative; z-index: 1; }
  /* Full screen: the photo whole; in a slideshow it drifts slowly, a different way each time. */
  .tp-viewer { position: fixed; inset: 0; z-index: 95; background: #000; overflow: hidden; }
  .tp-viewer img { position: absolute; inset: 0; width: 100%; height: 100%; object-fit: contain; }
  .tp-viewer img.drift { object-fit: cover; animation: drift 8s linear forwards; }
  .tp-viewer img.drift.d1 { animation-name: drift1; }
  .tp-viewer img.drift.d2 { animation-name: drift2; }
  .tp-viewer img.drift.d3 { animation-name: drift3; }
  @keyframes drift { from { transform: scale(1.02) translate(0, 0); } to { transform: scale(1.12) translate(-2%, -1%); } }
  @keyframes drift1 { from { transform: scale(1.12) translate(2%, 1%); } to { transform: scale(1.02) translate(0, 0); } }
  @keyframes drift2 { from { transform: scale(1.04) translate(2%, -1%); } to { transform: scale(1.12) translate(-1%, 1%); } }
  @keyframes drift3 { from { transform: scale(1.1) translate(-2%, 0); } to { transform: scale(1.03) translate(1%, -1%); } }
  .tp-caption { position: absolute; left: 0; right: 0; bottom: 0; display: grid; gap: .8vh; padding: 12vh var(--tv-x) 6vh;
    background: linear-gradient(rgba(0, 0, 0, 0), rgba(0, 0, 0, .7)); transition: opacity .6s var(--tv-ease); }
  .tp-caption.gone { opacity: 0; }
  .tp-caption b { font-size: var(--tv-h2); font-weight: 700; }
  .tp-caption span { font-size: var(--tv-small); color: rgba(255, 255, 255, .75); }
</style>
