<script>
  // Photos on a TV, as Home shows films: the photo in focus fills the screen behind its album (or date), with
  // Slideshow, Shuffle and the view; below, a row for each album (each folder of photos, in the NAS's own order), or,
  // by date, a row for this day in earlier years and one for each month, newest first. OK shows a photo full
  // screen (left and right through the rest, OK for a slideshow). Videos stay on the phone's Photos, under Videos. The slideshow drifts slowly over
  // each photo and fades to the next. Back closes the photo, then reaches the menu (the shell's).
  import { onMount, tick } from "svelte";
  import { fade } from "svelte/transition";
  import Icon from "../common/Icon.svelte";
  import { get, parentOf, thumbURL } from "../../helpers/data.svelte.js";

  let { active = true, onEdge = () => {} } = $props();

  let all = $state(null); // newest first
  let row = $state(-1), col = $state(0); // row -1: the buttons
  const cols = {};
  let btn = $state(0); // 0 Slideshow, 1 Shuffle, 2 the view
  let byAlbum = $state(localStorage.getItem("valt-tv-photos") !== "date");
  function flip() {
    byAlbum = !byAlbum;
    localStorage.setItem("valt-tv-photos", byAlbum ? "album" : "date");
    for (const k in cols) delete cols[k];
  }
  // An album's name, as the phone's Albums show it: its folders below the top one, "Trips · Goa".
  const albumName = (dir) => { const p = dir.split("/").filter(Boolean); return p.length > 1 ? p.slice(1).join(" · ") : p[0] || "Photos"; };
  let viewing = $state(null); // { list, i, show }

  const when = (e) => new Date((e.taken || e.mtime) * 1000);
  const rows = $derived.by(() => {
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
    if (today.length) out.push({ name: "On this day", items: today });
    const months = new Map();
    for (const e of all) {
      const d = when(e);
      const k = d.getFullYear() * 12 + d.getMonth();
      if (!months.has(k)) months.set(k, { name: d.toLocaleDateString(undefined, { month: "long", year: d.getFullYear() === now.getFullYear() ? undefined : "numeric" }), items: [] });
      months.get(k).items.push(e);
    }
    return [...out, ...months.values()];
  });
  const pictures = $derived(all || []);
  const cur = $derived(row >= 0 ? rows[row] : null);

  // The photo the screen shows: the one in focus, once the remote rests on it; on the buttons, the newest.
  const focused = $derived(row >= 0 ? rows[row]?.items[col] : pictures[0]);
  let shown = $state(null);
  let rest;
  $effect(() => {
    const f = focused;
    clearTimeout(rest);
    rest = setTimeout(() => (shown = f), shown ? 300 : 0);
  });
  const dateLine = (e) => when(e).toLocaleDateString(undefined, { weekday: "long", day: "numeric", month: "long", year: "numeric" });

  async function load() {
    try {
      const d = await get("api/photos");
      all = (d.entries || []).filter((e) => e.kind === "image").sort((a, b) => (b.taken || b.mtime) - (a.taken || a.mtime));
    } catch { all = []; }
  }

  function open(e, list) {
    viewing = { list, i: Math.max(0, list.indexOf(e)), show: false };
  }
  function slideshow(shuffle) {
    if (!pictures.length) return;
    const list = shuffle ? [...pictures].sort(() => Math.random() - 0.5) : pictures;
    viewing = { list, i: 0, show: true };
  }
  // The slideshow: a photo every seven seconds.
  $effect(() => {
    if (!viewing?.show) return;
    const t = setInterval(() => { viewing.i = (viewing.i + 1) % viewing.list.length; }, 7000);
    return () => clearInterval(t);
  });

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
      return;
    }
    if (row < 0) {
      if (k === "ArrowUp") onEdge();
      else if (k === "ArrowLeft") btn = Math.max(0, btn - 1);
      else if (k === "ArrowRight") btn = Math.min(2, btn + 1);
      else if (k === "ArrowDown") { if (rows.length) { row = 0; col = cols[0] ?? 0; } }
      else if (btn === 2) flip();
      else slideshow(btn === 1);
      return;
    }
    const r = rows[row];
    if (k === "ArrowLeft") col = Math.max(0, col - 1);
    else if (k === "ArrowRight") col = Math.min(r.items.length - 1, col + 1);
    else if (k === "ArrowUp" || k === "ArrowDown") {
      cols[row] = col;
      row = Math.max(-1, Math.min(rows.length - 1, row + (k === "ArrowUp" ? -1 : 1)));
      if (row >= 0) col = Math.min(cols[row] ?? 0, rows[row].items.length - 1);
    } else open(r.items[col], r.items);
  }
  export function back() {
    if (viewing) { viewing = null; return true; }
    return false;
  }

  onMount(() => {
    load();
    window.addEventListener("keydown", onKey, true);
    return () => window.removeEventListener("keydown", onKey, true);
  });
</script>

<div class="tp" class:active>
  <section class="tp-hero">
    {#key shown?.path}
      <div class="tp-hero-img" style:background-image={shown ? `url("${thumbURL(shown.path, shown.mtime, "l")}")` : "none"} transition:fade={{ duration: 450 }}></div>
    {/key}
    <div class="tp-shade"></div>
    <div class="tp-text">
      <p class="tp-kind">{cur ? (byAlbum ? "Album" : cur.name) : byAlbum ? "Albums" : "Photos"}</p>
      <h1>{cur && byAlbum ? cur.name : byAlbum && rows.length ? "Photos" : shown ? dateLine(shown) : all && !all.length ? "No photos yet" : ""}</h1>
      <p class="tp-meta">{cur && byAlbum ? [`${cur.items.length} ${cur.items.length === 1 ? "photo" : "photos"}`, shown ? dateLine(shown) : ""].filter(Boolean).join("  ·  ") : all ? [byAlbum ? `${rows.length} ${rows.length === 1 ? "album" : "albums"}` : "", `${all.length} ${all.length === 1 ? "photo" : "photos"}`].filter(Boolean).join("  ·  ") : ""}</p>
      {#if pictures.length}
        <div class="tp-actions">
          <span class="tp-btn" class:tv-focus={row < 0 && btn === 0}><Icon name="play" />Slideshow</span>
          <span class="tp-btn" class:tv-focus={row < 0 && btn === 1}>Shuffle</span>
          <span class="tp-btn quiet" class:tv-focus={row < 0 && btn === 2}>{byAlbum ? "By date" : "By album"}</span>
        </div>
      {/if}
    </div>
  </section>

  <main class="tp-rows">
    <div class="tp-track" style:transform="translate3d(0, calc({-Math.max(0, row)} * var(--row-h)), 0)">
      {#each rows as r, ri (r.key || r.name)}
        {#if ri >= Math.max(0, row) - 1 && ri <= Math.max(0, row) + 2}
          {@const c0 = ri === row ? col : cols[ri] ?? 0}
          <section class="tp-row" class:on={ri === row} style:top="calc({ri} * var(--row-h))">
            <h2>{r.name}<small>{r.items.length}</small></h2>
            <div class="tp-strip" style:transform="translate3d(calc({-Math.max(0, c0 - 1)} * var(--tile-step)), 0, 0)">
              {#each r.items as e, ci (e.path)}
                {#if ci >= c0 - 3 && ci <= c0 + 8}
                  <div class="tp-tile" class:tv-focus={ri === row && ci === col} style:left="calc({ci} * var(--tile-step))">
                    <img src={thumbURL(e.path, e.mtime)} alt="" loading="lazy" />
                  </div>
                {/if}
              {/each}
            </div>
          </section>
        {/if}
      {/each}
    </div>
  </main>

</div>

<!-- Over the menu: a photo is the whole screen. -->
{#if viewing}
  {@const p = viewing.list[viewing.i]}
  <div class="tp-viewer">
    {#key p.path}
      <img class:drift={viewing.show} class="d{viewing.i % 4}" src={thumbURL(p.path, p.mtime, "l")} alt={p.name} transition:fade={{ duration: 900 }} />
    {/key}
    <div class="tp-caption"><b>{byAlbum ? albumName(parentOf(p.path)) : dateLine(p)}</b>{#if byAlbum}<span>{dateLine(p)}</span>{/if}<span>{viewing.i + 1} of {viewing.list.length}{viewing.show ? " · Slideshow" : ""}</span></div>
  </div>
{/if}

<style>
  .tp { position: fixed; inset: 0; overflow: hidden; color: #fff; font-family: var(--sans); background: #000; --row-h: 30vh; --tile-w: 15vw; --tile-step: 16vw; }
  .tp-hero { position: absolute; inset: 0; }
  .tp-hero-img { position: absolute; inset: 0; background: #000 center / cover no-repeat; }
  .tp-shade { position: absolute; inset: 0; background: linear-gradient(rgba(0, 0, 0, .55), rgba(0, 0, 0, 0) 22%), linear-gradient(90deg, rgba(0, 0, 0, .8), rgba(0, 0, 0, 0) 60%),
    linear-gradient(0deg, #000 0%, #000 30%, rgba(0, 0, 0, .65) 45%, rgba(0, 0, 0, 0) 68%); }
  .tp-text { position: absolute; left: var(--tv-x); bottom: 47vh; max-width: 60vw; }
  .tp-kind { margin: 0 0 1vh; font-size: var(--tv-label); font-weight: 700; letter-spacing: .16em; text-transform: uppercase; color: rgba(255, 255, 255, .75); }
  h1 { margin: 0; font-size: var(--tv-h1); font-weight: 800; letter-spacing: -.02em; line-height: 1.05; min-height: 1em; }
  .tp-meta { margin: 1.2vh 0 0; font-size: var(--tv-small); color: rgba(255, 255, 255, .75); }
  .tp-actions { display: flex; gap: 1vw; margin-top: 3vh; }
  .tp-btn { display: inline-flex; align-items: center; gap: .6vw; height: 6.6vh; padding: 0 2.1vw; border-radius: 99vw; font-size: var(--tv-body); font-weight: 650;
    background: rgba(255, 255, 255, .18); backdrop-filter: blur(12px); transition: transform var(--tv-quick) var(--tv-ease), background .15s, color .15s; }
  .tp-btn.quiet { background: transparent; box-shadow: inset 0 0 0 1px rgba(255, 255, 255, .3); }
  .tp-btn :global(svg) { width: 1.3vw; height: 1.3vw; }
  .active .tp-btn.tv-focus { background: #fff; color: #000; transform: scale(var(--tv-grow)); box-shadow: var(--tv-lift); }
  .tp-rows { position: absolute; left: 0; right: 0; top: 58vh; bottom: 0; overflow: hidden; }
  .tp-track { position: absolute; inset: 0; transition: transform .38s var(--tv-ease); }
  .tp-row { position: absolute; left: 0; right: 0; height: var(--row-h); transition: opacity .3s; }
  .tp-row:not(.on) { opacity: .6; }
  .tp-row h2 { display: flex; align-items: baseline; gap: .8vw; margin: 0 var(--tv-x); font-size: var(--tv-h2); font-weight: 700; }
  .tp-row h2 small { font-size: var(--tv-small); font-weight: 500; color: rgba(255, 255, 255, .5); }
  .tp-strip { position: absolute; left: var(--tv-x); top: 5.6vh; width: 1px; transition: transform .32s var(--tv-ease); }
  .tp-tile { position: absolute; top: 0; width: var(--tile-w); aspect-ratio: 4 / 3; border-radius: .8vw; overflow: hidden; background: #1c1c1e;
    transition: transform var(--tv-quick) var(--tv-ease), box-shadow var(--tv-quick); }
  .tp-tile img { width: 100%; height: 100%; object-fit: cover; display: block; }
  .active .tp-tile.tv-focus { transform: scale(var(--tv-grow)); box-shadow: var(--tv-ring), var(--tv-lift); z-index: 1; }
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
  .tp-caption { position: absolute; left: var(--tv-x); bottom: 5vh; display: grid; gap: .6vh; text-shadow: 0 .2vh 1.5vh rgba(0, 0, 0, .9); }
  .tp-caption b { font-size: var(--tv-h2); }
  .tp-caption span { font-size: var(--tv-small); color: rgba(255, 255, 255, .8); }
</style>
