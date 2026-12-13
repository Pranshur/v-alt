<script>
  // Media on a TV: the title in focus fills the screen (its artwork edge to edge; its name, details and story, My List
  // and More info over it), and rows of large landscape tiles below. Search is the same screen with a box to type in
  // where the featured title would be. The remote starts on Play; Up from the card reaches the menu (onEdge). OK on a tile opens
  // the title (Play or Resume, a series' seasons and episodes); Continue watching plays straight away.
  import { onMount, tick, untrack } from "svelte";
  import { detailsFor, groupLibrary, hours, ownedMatch, seasonDetails } from "../../helpers/media.js";
  import { loadMyList, myList, onMyList, toggleMyList } from "../../helpers/mylist.svelte.js";
  import { tmdbDetails, tmdbList, tmdbSearch } from "../../helpers/discover.js";
  import { fade, fly, scale } from "svelte/transition";
  import { cubicOut } from "svelte/easing";
  import { get } from "../../helpers/data.svelte.js";
  import { inApp, playInApp } from "../../helpers/app.js";
  import { dimForFilm } from "../../helpers/moviemode.js";
  import { thumbURL } from "../../helpers/data.svelte.js";
  import Icon from "../common/Icon.svelte";

  let { filter = "all", active = true, onEdge = () => {} } = $props();
  // A title not on the NAS is only shown here, with My List: recommendations never offer to download.
  let titles = $state([]); // films and series on the NAS
  let progress = $state([]); // where each was left, newest first
  let infos = $state({}); // title key -> film database details (poster, backdrop, overview, rating)
  let loaded = $state(false);

  // Where the remote is: on Home a row and a card; on a title a part (buttons, seasons, episodes) and a place in it.
  let page = $state(null); // null for Home, or the title open
  // Where the remote is: row -1 is the card of recommendations (its buttons; left and right beyond them, the previous
  // and next recommendation); 0 and on, the rows, where the card shows the tile in focus.
  let row = $state(-1), col = $state(0);
  let heroCol = $state(1); // 0 My List, 1 More info
  const cols = $state({}); // each Home row remembers its card
  let part = $state(0), spot = $state(0);
  let season = $state(0);
  let episodes = $state(null); // the open series' season, from the film database

  const label = (it) => (it.season ? `S${it.season} E${it.episode}` : it.episode ? `Episode ${it.episode}` : "");
  const progOf = (path) => progress.find((p) => p.path === path);

  async function load() {
    try {
      const [lib, prog] = await Promise.all([get("api/library"), get("api/progress")]);
      titles = [...groupLibrary(lib.entries || [], "movie"), ...groupLibrary(lib.entries || [], "tv")].sort((a, b) => b.added - a.added);
      progress = prog.items || [];
    } catch { /* tried again when the app comes back */ }
    loaded = true;
    loadMyList();
  }

  // Search: what's on the NAS by name first, then the film database's (those only to add to My List).
  let query = $state("");
  let found = $state([]);
  let searchEl = $state();
  let searching;
  $effect(() => {
    const q = query.trim();
    if (filter !== "search" || q.length < 2) { found = []; return; }
    const ctl = new AbortController();
    clearTimeout(searching);
    searching = setTimeout(() => tmdbSearch(q, ctl.signal).then((xs) => {
      for (const x of xs) if (!infos[x.id]) infos[x.id] = x;
      found = xs;
    }).catch(() => {}), 350);
    return () => { clearTimeout(searching); ctl.abort(); };
  });
  const words = (x) => x.toLowerCase().normalize("NFD").replace(/[^a-z0-9 ]/g, "");
  const ownMatches = $derived(query.trim().length < 1 ? [] : titles.filter((t) => words(t.title).includes(words(query.trim()))));

  // Continue watching: what was started and not finished, a series by its latest episode, newest first.
  const resume = $derived.by(() => {
    const out = [], seen = new Set();
    for (const p of progress) {
      if (!p.resumeAt) continue;
      const t = titles.find((x) => x.items.some((it) => it.path === p.path));
      if (!t || seen.has(t.key)) continue;
      seen.add(t.key);
      out.push({ t, it: t.items.find((it) => it.path === p.path), p });
    }
    return out.slice(0, 12);
  });
  // A title from the film database that isn't on the NAS: shown like the rest; its page offers My List.
  const extTitle = (x) => ({ key: x.id, kind: x.kind, title: x.title, year: x.year || "", items: [], ext: x });
  const asTitle = (x) => ownedMatch(x, titles) || extTitle(x);
  // Everything on My List: what's on the NAS ready to play, the rest to get.
  const listed = $derived((myList.items || []).map((x) => asTitle({ ...x, id: x.id })));
  // Recommendations, as Discover makes them on the phone: what's trending and popular, and what's like what's here.
  let recs = $state([]);
  async function loadRecs(which) {
    const base = which === "movie"
      ? [["Popular films", "movie/popular", "movie"], ["Top rated films", "movie/top_rated", "movie"]]
      : which === "tv"
      ? [["Popular series", "tv/popular", "tv"], ["Top rated series", "tv/top_rated", "tv"]]
      : which === "all"
      ? [["Trending this week", "trending/all/week", ""], ["Popular films", "movie/popular", "movie"], ["Popular series", "tv/popular", "tv"], ["Top rated", "movie/top_rated", "movie"]]
      : [];
    const lists = await Promise.all(base.map(([, path, kind]) => tmdbList(path, kind).catch(() => [])));
    let out = base.map(([name], k) => ({ name, items: lists[k] || [] }));
    // Because you have: the film database's picks for the newest titles here.
    for (const t of titles.filter((t) => which === "all" || t.kind === which).slice(0, 2)) {
      const d = infos[t.key] || (await detailsFor(t).catch(() => null));
      if (!d?.id) continue;
      const [kind, id] = d.id.split(":");
      const items = (await tmdbList(`${kind}/${id}/recommendations`, kind).catch(() => [])).filter((x) => !ownedMatch(x, titles));
      if (items.length) out.splice(1, 0, { name: `Because you have ${d.title}`, items });
    }
    for (const r of out) for (const x of r.items) if (!infos[x.id]) infos[x.id] = x; // what the film database said, for the card
    if (which === filter) recs = out.filter((r) => r.items.length);
  }
  $effect(() => { const f = filter; if (loaded) untrack(() => loadRecs(f)); });
  const recRows = $derived(recs.map((r) => ({ name: r.name, cards: r.items.slice(0, 20).map((x) => ({ t: asTitle(x) })) })));
  const kindOK = (t) => filter === "all" || filter === "list" || filter === "library" || t.kind === filter;
  const rows = $derived((filter === "search" ? [
    { name: "On your NAS", cards: ownMatches.map((t) => ({ t })) },
    { name: "More titles", cards: found.filter((x) => !ownedMatch(x, titles)).map((x) => ({ t: extTitle(x) })) },
  ] : filter === "list" ? [
    { name: "My List", cards: listed.map((t) => ({ t })) },
  ] : filter === "library" ? [
    // Everything on the NAS.
    resume.length && { name: "Continue watching", wide: true, cards: resume.map((r) => ({ t: r.t, it: r.it, p: r.p })) },
    { name: "Films", cards: titles.filter((t) => t.kind === "movie").map((t) => ({ t })) },
    { name: "Series", cards: titles.filter((t) => t.kind === "tv").map((t) => ({ t })) },
    { name: "Recently added", cards: titles.slice(0, 16).map((t) => ({ t })) },
  ] : filter === "all" ? [
    // Home: what's under way and saved, what's out there, and one row of what's on the NAS (the Library has the rest).
    resume.length && { name: "Continue watching", wide: true, cards: resume.map((r) => ({ t: r.t, it: r.it, p: r.p })) },
    listed.length && { name: "My List", cards: listed.map((t) => ({ t })) },
    recRows[0],
    { name: "On your NAS", cards: titles.slice(0, 20).map((t) => ({ t })) },
    ...recRows.slice(1),
  ] : [
    resume.filter((r) => kindOK(r.t)).length && { name: "Continue watching", wide: true, cards: resume.filter((r) => kindOK(r.t)).map((r) => ({ t: r.t, it: r.it, p: r.p })) },
    recRows[0],
    { name: filter === "movie" ? "Your films" : "Your series", cards: titles.filter((t) => t.kind === filter).map((t) => ({ t })) },
    ...recRows.slice(1),
  ]).filter((r) => r && r.cards.length));
  // A different set of rows: from the top.
  $effect(() => { filter; row = -1; col = 0; heroCol = 1; page = null; });
  // What the card shows: on its buttons, the title featured (what's under way, or the newest); on a tile, that tile's.
  // The top card: recommendations (what's trending, and not on the NAS yet), gone through with
  // left and right; where there are none, what's first in the rows.
  let rotate = $state(0);
  const billboard = $derived(filter === "search" ? [] : (recRows[0]?.cards || []).filter((c) => c.t.ext).slice(0, 10));
  const featured = $derived(billboard.length ? billboard[rotate % billboard.length] : rows[0]?.cards[0] || null);

  const onCard = $derived(row < 0 && billboard.length > 0);
  const focused = $derived(page ? { t: page } : filter === "search" && row < 0 ? null : (row < 0 || !active) && featured ? featured : rows[Math.max(0, row)]?.cards[Math.min(col, (rows[Math.max(0, row)]?.cards.length || 1) - 1)]);
  // The card shows the title in focus once the remote has rested on it a moment: moving quickly
  // along a row doesn't load and draw a big picture for every tile passed.
  let shownFocus = $state(null);
  let restTimer;
  $effect(() => {
    const f = focused;
    clearTimeout(restTimer);
    if (!untrack(() => shownFocus) || !f || page) { shownFocus = f; return; }
    restTimer = setTimeout(() => (shownFocus = f), 260);
  });
  const info = $derived(shownFocus ? infos[shownFocus.t.key] : null);

  // Details for what's on screen, a few at a time; each title's once.
  const asked = new Set();
  function want(t) {
    if (!t || t.ext || asked.has(t.key)) return;
    asked.add(t.key);
    detailsFor(t).then((d) => { if (d) infos[t.key] = d; }).catch(() => {});
  }
  $effect(() => {
    for (const r of rows) for (const c of r.cards.slice(0, 10)) want(c.t);
  });
  $effect(() => {
    const r = rows[row];
    if (r) for (const c of r.cards.slice(Math.max(0, col - 2), col + 8)) want(c.t);
  });

  $effect(() => { if (active && filter === "search" && !page && row < 0) tick().then(() => searchEl?.focus()); });

  // ---- A title ----
  const seasonsOf = (t) => [...new Set(t.items.map((it) => it.season || 0))];
  const shown = $derived(page && page.kind === "tv" ? page.items.filter((it) => (it.season || 0) === season) : []);
  const next = $derived.by(() => {
    if (!page || page.ext || !page.items.length) return null;
    if (page.kind === "movie") return { it: page.items[0], p: progOf(page.items[0].path) };
    // The episode after the last one watched, or the one under way.
    let last = -1;
    page.items.forEach((it, i) => { const p = progOf(it.path); if (p && (p.watched || p.resumeAt)) last = Math.max(last, i); });
    const i = last < 0 ? 0 : progOf(page.items[last].path)?.watched ? Math.min(last + 1, page.items.length - 1) : last;
    return { it: page.items[i], p: progOf(page.items[i].path) };
  });
  // A series' episode to go on with: after the last one watched, or the one under way.
  function nextOf(t) {
    let last = -1;
    t.items.forEach((it, i) => { const p = progOf(it.path); if (p && (p.watched || p.resumeAt)) last = Math.max(last, i); });
    return t.items[last < 0 ? 0 : progOf(t.items[last].path)?.watched ? Math.min(last + 1, t.items.length - 1) : last];
  }
  // A title page's more: running time, genres, who's in it, and titles like it.
  let more = $state(null);
  $effect(() => {
    const t = page, i = t && (t.ext || infos[t.key]);
    more = null;
    if (i?.id) tmdbDetails(i).then((d) => { if (page === t) more = d; }).catch(() => {});
  });
  const similar = $derived((more?.similar || []).map((x) => asTitle(x)).filter((t) => t.key !== page?.key).slice(0, 15));
  // The buttons: Play (or Resume), Start over when it's under way, and My List.
  const listItem = $derived.by(() => {
    if (!page) return null;
    if (page.ext) return page.ext;
    const i = infos[page.key];
    return i?.id ? { id: i.id, kind: page.kind, title: i.title || page.title, year: i.year || page.year, poster: i.poster || "" } : null;
  });
  const acts = $derived(page ? [
    ...(page.ext ? [] : ["play"]),
    ...(!page.ext && next?.p?.resumeAt ? ["again"] : []),
    ...(listItem ? ["list"] : []),
  ] : []);
  // The parts of a title page, top to bottom: the buttons, the seasons, the episodes, titles like it.
  const parts = $derived(page ? [acts.length, page.kind === "tv" && seasonsOf(page).length > 1 ? seasonsOf(page).length : 0, shown.length, similar.length] : []);
  // A series' page slides up to show titles like it under its episodes.
  const lift = $derived(page && part === 3 && (parts[1] || parts[2]) ? -34 : 0);

  let stack = []; // the title pages gone through to this one, for Back
  function openTitle(t) {
    if (page) stack.push(page);
    page = t;
    part = 0;
    spot = 0;
    season = t.kind === "tv" && t.items.length ? (next?.it?.season ?? t.items[0].season ?? 0) : 0;
    history.pushState({ tv: t.key }, "", "#/tv/" + encodeURIComponent(t.key));
    want(t);
  }
  $effect(() => {
    if (page?.kind !== "tv") return;
    const i = infos[page.key];
    episodes = null;
    if (i && season) seasonDetails(i, season).then((m) => (episodes = m)).catch(() => {});
  });
  // Opening a series: on the season it's up to.
  $effect(() => {
    if (page?.kind === "tv" && next?.it) season = next.it.season ?? season;
  });

  function play(t, it, start) {
    const i = infos[t.key];
    const queue = t.kind === "tv" ? t.items.slice(t.items.indexOf(it) + 1).map((x) => entryOf(t, x)) : [];
    const e = { ...entryOf(t, it), queue, about: i ? { title: i.title, year: i.year, overview: i.overview, rating: i.rating } : null, ...(start != null ? { start } : {}) };
    if (inApp) { dimForFilm(); playInApp(e); }
    else window.open(new URL(`api/file?path=${encodeURIComponent(it.path)}`, location.href), "_blank");
  }
  function entryOf(t, it) {
    const ep = t.kind === "tv" && episodes && it.season === season ? episodes.get(it.episode) : null;
    return { path: it.path, name: it.name, subtitle: it.subtitle, title: t.title, detail: t.kind === "tv" ? [label(it), ep?.name].filter(Boolean).join(" · ") : t.year,
      still: ep?.still || (t.kind === "tv" ? thumbURL(it.path, it.mtime) : "") };
  }

  // ---- The remote ----
  function onKey(ev) {
    const k = ev.key;
    if (!active || !["ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight", "Enter", " "].includes(k)) return;
    // Typing a search: the box has the keys, but Up and Down leave it.
    if (!page && filter === "search" && row < 0) {
      if (k === "ArrowUp") { ev.preventDefault(); ev.stopImmediatePropagation(); searchEl?.blur(); onEdge(); return; }
      if (k === "ArrowDown") { ev.preventDefault(); ev.stopImmediatePropagation(); if (rows.length) { searchEl?.blur(); row = 0; col = 0; } return; }
      if (document.activeElement !== searchEl) { ev.preventDefault(); ev.stopImmediatePropagation(); searchEl?.focus(); }
      return;
    }
    ev.preventDefault();
    ev.stopImmediatePropagation();
    if (page) titleKey(k);
    else homeKey(k);
  }
  // Back: a title open closes to its rows; otherwise it's the rail's (says whether it did something).
  export function back() {
    if (page) { history.back(); return true; }
    return false;
  }
  function homeKey(k) {
    if (row < 0) {
      const n = billboard.length;
      if (!n) { if (k === "ArrowDown" && rows.length) row = 0; else if (k === "ArrowUp") onEdge(); return; }
      if (k === "ArrowLeft") { if (heroCol === 1) heroCol = 0; else { rotate = (rotate - 1 + n) % n; heroCol = 1; } }
      else if (k === "ArrowRight") { if (heroCol === 0) heroCol = 1; else { rotate = (rotate + 1) % n; heroCol = 0; } }
      else if (k === "ArrowUp") onEdge();
      else if (k === "ArrowDown") { if (rows.length) { row = 0; col = cols[0] ?? 0; } }
      else if (featured) {
        if (heroCol === 0 && featured.t.ext) toggleMyList(featured.t.ext);
        else openTitle(featured.t);
      }
      return;
    }
    if (k === "ArrowUp" && row === 0) { if (billboard.length || filter === "search") row = -1; else onEdge(); return; }
    const r = rows[row];
    if (!r) return;
    if (k === "ArrowLeft") col = Math.max(0, col - 1);
    else if (k === "ArrowRight") col = Math.min(r.cards.length - 1, col + 1);
    else if (k === "ArrowUp" || k === "ArrowDown") {
      cols[row] = col;
      row = Math.max(0, Math.min(rows.length - 1, row + (k === "ArrowUp" ? -1 : 1)));
      col = Math.min(cols[row] ?? 0, rows[row].cards.length - 1);
    } else {
      const c = r.cards[col];
      if (c.it && c.p) play(c.t, c.it); // Continue watching: straight back in
      else openTitle(c.t);
    }
    scrollRow();
  }
  function titleKey(k) {
    const n = (i) => parts[i] || 0;
    if (k === "ArrowUp" || k === "ArrowDown") {
      let p = part;
      do p += k === "ArrowUp" ? -1 : 1; while (p >= 0 && p < 4 && !n(p));
      if (p >= 0 && p < 4) {
        part = p;
        spot = p === 1 ? seasonsOf(page).indexOf(season) : p === 2 ? Math.max(0, shown.indexOf(next?.it)) : 0;
      }
    } else if (k === "ArrowLeft" || k === "ArrowRight") {
      spot = Math.max(0, Math.min(n(part) - 1, spot + (k === "ArrowLeft" ? -1 : 1)));
      if (part === 1) season = seasonsOf(page)[spot];
    } else if (part === 0) {
      const a = acts[spot];
      if (a === "play") play(page, next.it);
      else if (a === "again") play(page, next.it, 0);
      else if (a === "list") toggleMyList(listItem);
    }
    else if (part === 2) play(page, shown[spot]);
    else if (part === 3 && similar[spot]) openTitle(similar[spot]);
    scrollRow();
  }

  // The focused card in view: its row slides along, and the rows slide up.
  let rowsEl = $state(), epsEl = $state(), simEl = $state();
  async function scrollRow() {
    await tick();
    if (page) { for (const el of [epsEl, simEl]) el?.querySelector(".tv-focus")?.scrollIntoView({ block: "nearest", inline: "center", behavior: "instant" }); return; }
    // Home draws only what's on screen in place, so there's nothing to scroll.
  }


  onMount(() => {
    load();
    window.addEventListener("keydown", onKey, true);
    // Android's Back: from a title, to Home.
    const onPop = () => {
      if (!location.hash.startsWith("#/tv/")) { page = null; stack = []; return; }
      const back = stack.pop();
      if (back) { page = back; part = 0; spot = 0; }
    };
    window.addEventListener("popstate", onPop);
    // Back from the player: where things were left has changed.
    const again = () => get("api/progress").then((d) => (progress = d.items || [])).catch(() => {});
    window.addEventListener("vault-resumed", again);
    return () => {
      window.removeEventListener("keydown", onKey, true);
      window.removeEventListener("popstate", onPop);
      window.removeEventListener("vault-resumed", again);
    };
  });

  const pct = (p) => (p && p.duration ? Math.min(100, (p.position / p.duration) * 100) : 0);
  const meta = (t, i) => [i?.year || t.year, i?.rating ? `★ ${i.rating.toFixed(1)}` : "", t.kind === "tv" && !t.ext ? (seasonsOf(t).length > 1 ? `${seasonsOf(t).length} seasons` : `${t.items.length} ${t.items.length === 1 ? "episode" : "episodes"}`) : ""].filter(Boolean).join("  ·  ");
</script>

<div class="tv-app" class:active class:searching={filter === "search" && !page}>

  {#if !page}
    {@const t = shownFocus?.t}
    <section class="tv-hero">
      {#key info?.backdrop}
        <div class="tv-hero-img" style:background-image={info?.backdrop ? `url("${info.backdrop}")` : "none"} in:fade={{ duration: 420 }} out:fade={{ duration: 420 }}></div>
      {/key}
      <div class="tv-hero-shade"></div>
      {#if billboard.length > 1 && (row < 0 || !active)}
        <span class="tv-chev left" class:lit={onCard}>‹</span><span class="tv-chev right" class:lit={onCard}>›</span>
        <div class="tv-dots">{#each billboard as _, i (i)}<i class:on={i === rotate % billboard.length}></i>{/each}</div>
      {/if}
      {#if filter === "search"}
        <label class="tv-search" class:tv-focus={active && row < 0}>
          <span class="tv-search-glyph"><Icon name="search" /></span>
          <input bind:this={searchEl} bind:value={query} placeholder="Films and series" autocomplete="off" spellcheck="false" enterkeyhint="search" />
        </label>
        {#if query.trim().length >= 2 && !rows.length}<p class="tv-none">Nothing called “{query.trim()}”.</p>{/if}
      {/if}
      {#key t?.key}
      <div class="tv-hero-text" in:fly={{ y: 18, duration: 380, delay: 60, easing: cubicOut }}>
        {#if t}
          <p class="tv-kind">{[t.kind === "tv" ? "Series" : "Film", shownFocus.p ? "Continue watching" : t.ext ? "Not on your NAS" : "On your NAS"].filter(Boolean).join("  ·  ")}</p>
          <h1>{info?.title || t.title}</h1>
          <p class="tv-meta">{[meta(t, info), shownFocus.it && t.kind === "tv" ? label(shownFocus.it) : ""].filter(Boolean).join("  ·  ")}</p>
          {#if shownFocus.p}<p class="tv-resume"><span class="tv-resume-bar"><i style:width="{pct(shownFocus.p)}%"></i></span>{Math.max(1, Math.round((shownFocus.p.duration - shownFocus.p.position) / 60))} min left</p>{/if}
          {#if info?.overview}<p class="tv-about short">{info.overview}</p>{/if}
          {#if t.ext && (row < 0 || !active)}
            <div class="tv-actions">
              <span class="tv-btn" class:tv-focus={onCard && heroCol === 0}>{onMyList(t.ext.id) ? "✓  On My List" : "+  My List"}</span>
              <span class="tv-btn" class:tv-focus={onCard && heroCol === 1}>More info</span>
            </div>
          {/if}

        {:else if loaded}
          <h1>Nothing here yet</h1>
          <p class="tv-about">{filter === "list" ? "Titles you add to My List show here." : "Films and series on the NAS show here."}</p>
        {/if}
      </div>
      {/key}
    </section>
    <!-- The rows: the list glides up and down, each row glides along with the tile in focus in
         its second place, and the tile in focus grows. Only rows and tiles near the remote are drawn (each in its own
         place, so they stay put while the list moves); the TV's graphics chip does the gliding, not its processor. -->
    <main class="tv-rows" bind:this={rowsEl}>
      <div class="tv-track" style:transform="translate3d(0, calc({-Math.max(0, row)} * var(--row-h)), 0)">
        {#each rows as r, ri (r.name)}
          {#if ri >= Math.max(0, row) - 1 && ri <= Math.max(0, row) + 2}
            {@const c0 = ri === row ? col : cols[ri] ?? 0}
            <section class="tv-row" class:active={ri === row} style:top="calc({ri} * var(--row-h))">
              <h2>{r.name}</h2>
              <div class="tv-strip" style:transform="translate3d(calc({-Math.max(0, c0 - 1)} * var(--tile-step)), 0, 0)">
                {#each r.cards as c, ci (c.t.key + (c.it?.path || ""))}
                  {#if ci >= c0 - 3 && ci <= c0 + 7}
                    {@const i = infos[c.t.key]}
                    <div class="tv-card" class:tv-focus={ri === row && ci === col} style:left="calc({ci} * var(--tile-step))">
                      <div class="tv-img" style:background-image={i?.backdrop ? `url("${i.backdrop.replace("/w1280/", "/w300/")}")` : i?.poster ? `url("${i.poster}")` : "none"}>
                        <span>{i?.title || c.t.title}</span>
                        {#if c.p}<div class="tv-bar"><i style:width="{pct(c.p)}%"></i></div>{/if}
                      </div>
                    </div>
                  {/if}
                {/each}
              </div>
            </section>
          {/if}
        {/each}
      </div>
    </main>
  {:else}
    {@const i = infos[page.key]}
    {@const facts = [meta(page, i), more?.runtime && page.kind === "movie" ? hours(more.runtime) : "", ...(more?.genres || [])].filter(Boolean).join("  ·  ")}
    <div class="tv-page" style:transform="translate3d(0, {lift}vh, 0)">
    <section class="tv-hero tv-title" class:solo={!parts[1] && !shown.length && !similar.length} in:scale={{ start: 0.96, duration: 320, easing: cubicOut }}>
      <div class="tv-hero-img" style:background-image={i?.backdrop || page.ext?.backdrop ? `url("${i?.backdrop || page.ext.backdrop}")` : "none"}></div>
      <div class="tv-hero-shade"></div>
      <div class="tv-hero-text">
        <p class="tv-kind">{[page.kind === "tv" ? "Series" : "Film", page.ext ? "Not on your NAS" : ""].filter(Boolean).join("  ·  ")}</p>
        <h1>{i?.title || page.title}</h1>
        <p class="tv-meta">{facts}</p>
        {#if i?.overview || page.ext?.overview}<p class="tv-about">{i?.overview || page.ext.overview}</p>{/if}
        {#if more?.cast?.length}<p class="tv-cast">Starring {more.cast.slice(0, 3).map((c) => c.name).join(", ")}</p>{/if}
        <div class="tv-actions">
          {#each acts as a, ai (a)}
            <span class="tv-btn" class:tv-focus={part === 0 && spot === ai}>
              {#if a === "play"}▶&nbsp; {[next?.p?.resumeAt ? "Resume" : "Play", page.kind === "tv" && next?.it ? label(next.it) : ""].filter(Boolean).join(" ")}
              {:else if a === "again"}↺&nbsp; Start over
              {:else}{onMyList(listItem.id) ? "✓  On My List" : "+  My List"}{/if}
            </span>
          {/each}
          {#if next?.p?.resumeAt}<span class="tv-left">{Math.max(1, Math.round((next.p.duration - next.p.position) / 60))} min left</span>{/if}
        </div>
      </div>
    </section>
    {#if parts[1] || shown.length || similar.length}
      <main class="tv-lower">
        {#if parts[1]}
          <div class="tv-seasons">
            {#each seasonsOf(page) as sn, si (sn)}<span class="tv-pill" class:on={sn === season} class:tv-focus={part === 1 && spot === si}>Season {sn}</span>{/each}
          </div>
        {/if}
        {#if shown.length}
          <div class="tv-cards" class:dim={part === 3} bind:this={epsEl}>
            {#each shown as it, ei (it.path)}
              {@const ep = episodes?.get(it.episode)}
              {@const p = progOf(it.path)}
              <div class="tv-card" class:tv-focus={part === 2 && spot === ei}>
                <div class="tv-img" style:background-image={`url("${ep?.still || thumbURL(it.path, it.mtime)}")`}>
                  <span><b>{label(it)}</b>{ep?.name ? ` · ${ep.name}` : ""}</span>
                  {#if p}<div class="tv-bar"><i style:width="{p.watched ? 100 : pct(p)}%"></i></div>{/if}
                </div>
              </div>
            {/each}
          </div>
        {/if}
        {#if similar.length}
          <h2 class="tv-lower-name">More like this</h2>
          <div class="tv-cards" bind:this={simEl}>
            {#each similar as t, si (t.key)}
              {@const x = t.ext || infos[t.key]}
              <div class="tv-card" class:tv-focus={part === 3 && spot === si}>
                <div class="tv-img" style:background-image={x?.backdrop ? `url("${x.backdrop.replace("/w1280/", "/w300/")}")` : x?.poster ? `url("${x.poster}")` : "none"}>
                  <span>{x?.title || t.title}</span>
                </div>
              </div>
            {/each}
          </div>
        {/if}
      </main>
    {/if}
    </div>
  {/if}
</div>

<style>
  /* Sizes and the look of where the remote is: tv.css. Big pictures are drawn on layers of their own, once: a tile
     changing redraws only the tile. */
  .tv-app { position: fixed; inset: 0; overflow: hidden; color: #fff; font-family: var(--sans); background: #000;
    --row-h: 30vh; --tile-w: 17.2vw; --tile-step: 18.4vw; --text-bottom: 47vh; }
  .tv-hero { position: absolute; inset: 0; overflow: hidden; background: #000; contain: strict; will-change: transform; }
  .tv-hero-img { position: absolute; inset: 0; background: #000 center 20% / cover no-repeat; }
  /* The artwork fades into black under the menu, behind the words and under the rows. */
  .tv-hero-shade { position: absolute; inset: 0; background:
    linear-gradient(rgba(0, 0, 0, .55), rgba(0, 0, 0, 0) 22%),
    linear-gradient(90deg, rgba(0, 0, 0, .88) 0%, rgba(0, 0, 0, .55) 34%, rgba(0, 0, 0, 0) 62%),
    linear-gradient(0deg, #000 0%, #000 30%, rgba(0, 0, 0, .7) 45%, rgba(0, 0, 0, 0) 68%); }
  .tv-hero-text { position: absolute; z-index: 1; left: var(--tv-x); bottom: var(--text-bottom); max-width: 44vw; }
  .tv-hero.solo { --text-bottom: 14vh; }
  .tv-chev { position: absolute; z-index: 1; top: 32vh; transform: translateY(-50%); font-size: 3.4vw; line-height: 1; color: rgba(255, 255, 255, .3); }
  .tv-chev.left { left: 1.2vw; }
  .tv-chev.right { right: 1.2vw; }
  .tv-chev.lit { color: rgba(255, 255, 255, .85); }
  .tv-dots { position: absolute; z-index: 1; right: var(--tv-x); bottom: var(--text-bottom); display: flex; gap: .45vw; }
  .tv-dots i { width: .5vw; height: .5vw; border-radius: 50%; background: rgba(255, 255, 255, .35); transition: width .3s var(--tv-ease); }
  .tv-dots i.on { width: 1.4vw; border-radius: .5vw; background: #fff; }
  .tv-kind { margin: 0 0 1vh; font-size: var(--tv-label); font-weight: 700; letter-spacing: .16em; text-transform: uppercase; color: rgba(255, 255, 255, .75); }
  h1 { margin: 0; font-size: var(--tv-display); font-weight: 800; letter-spacing: -.03em; line-height: 1.02; text-wrap: balance; }
  .tv-meta { margin: 1.3vh 0 0; font-size: var(--tv-small); font-weight: 600; color: rgba(255, 255, 255, .85); }
  .tv-resume { display: flex; align-items: center; gap: .9vw; margin: 1.4vh 0 0; font-size: var(--tv-small); color: rgba(255, 255, 255, .85); }
  .tv-resume-bar { width: 13vw; height: .55vh; border-radius: 1vh; background: rgba(255, 255, 255, .3); overflow: hidden; }
  .tv-resume-bar i { display: block; height: 100%; background: #fff; }
  .tv-about { margin: 1.5vh 0 0; font-size: var(--tv-body); line-height: 1.42; color: rgba(255, 255, 255, .85); display: -webkit-box; -webkit-line-clamp: 3; -webkit-box-orient: vertical; overflow: hidden; }
  .tv-about.short { -webkit-line-clamp: 2; }
  .tv-about.long { -webkit-line-clamp: 4; }
  /* Buttons: see-through until the remote is on one; then it's white, grows and lifts. */
  .tv-actions { display: flex; align-items: center; gap: 1vw; margin-top: 3vh; }
  .tv-btn { display: inline-flex; align-items: center; height: 6.6vh; padding: 0 2.1vw; border-radius: 99vw; font-size: var(--tv-body); font-weight: 650;
    background: rgba(255, 255, 255, .18); color: #fff; backdrop-filter: blur(12px); transition: transform var(--tv-quick) var(--tv-ease), background .15s, color .15s, box-shadow var(--tv-quick); }
  .active .tv-btn.tv-focus { transform: scale(var(--tv-grow)); background: #fff; color: #000; box-shadow: var(--tv-lift); }
  .tv-left { font-size: var(--tv-small); color: rgba(255, 255, 255, .75); }
  /* Search: one big box where the featured title would be. */
  .tv-search { position: absolute; z-index: 2; left: var(--tv-x); right: var(--tv-x); top: calc(var(--bar) + 6vh); display: flex; align-items: center; gap: 1.2vw;
    height: 10vh; padding: 0 2vw; border-radius: 1.2vw; background: rgba(255, 255, 255, .1); transition: background .15s, box-shadow var(--tv-quick), transform var(--tv-quick) var(--tv-ease); }
  .tv-search.tv-focus { background: rgba(255, 255, 255, .16); box-shadow: var(--tv-ring), var(--tv-lift); }
  .tv-search-glyph { display: grid; color: rgba(255, 255, 255, .6); }
  .tv-search-glyph :global(svg) { width: 2.2vw; height: 2.2vw; stroke-width: 2.2; }
  .tv-search input { flex: 1; min-width: 0; border: 0; outline: 0; background: none; color: #fff; font: 700 2.4vw/1 var(--sans); letter-spacing: -.02em; }
  .tv-search input::placeholder { color: rgba(255, 255, 255, .35); }
  .tv-none { position: absolute; z-index: 1; left: var(--tv-x); top: calc(var(--bar) + 19vh); margin: 0; font-size: var(--tv-body); color: rgba(255, 255, 255, .65); }
  /* Searching, the results come up under the box, the title in focus dimly behind them. */
  .searching .tv-hero-text { display: none; }
  .searching .tv-hero-img { opacity: .45; }
  .searching .tv-rows { top: 34vh; }
  /* The rows: the list glides up and down, each row along; the tile in focus grows, lifts and takes the ring. */
  .tv-rows { position: absolute; left: 0; right: 0; top: 58vh; bottom: 0; overflow: hidden; contain: strict; will-change: transform; }
  /* A title page: the picture and words, then its seasons, episodes and titles like it under them; the whole page
     slides up to reach the last. */
  .tv-page { position: absolute; inset: 0; transition: transform .45s var(--tv-ease); will-change: transform; }
  .tv-lower { position: absolute; left: 0; right: 0; top: 60vh; }
  .tv-lower-name { margin: 2vh var(--tv-x) 0; font-size: var(--tv-h2); font-weight: 700; }
  .tv-cards.dim { opacity: .5; }
  .tv-cast { margin: 1.2vh 0 0; font-size: var(--tv-small); color: rgba(255, 255, 255, .6); }
  .tv-track { position: absolute; inset: 0; transition: transform .38s var(--tv-ease); will-change: transform; }
  .tv-row { position: absolute; left: 0; right: 0; height: var(--row-h); transition: opacity .3s; }
  .tv-strip { position: absolute; left: var(--tv-x); top: 5.6vh; height: calc(var(--tile-w) * 9 / 16 + 3vh); width: 1px; transition: transform .32s var(--tv-ease); will-change: transform; }
  .tv-row h2 { margin: 0 var(--tv-x); font-size: var(--tv-h2); font-weight: 700; letter-spacing: -.01em; color: rgba(255, 255, 255, .92); }
  .tv-cards { display: flex; gap: 1.2vw; padding: 1.6vh var(--tv-x) 3vh; overflow: hidden; scroll-padding: 0 var(--tv-x); }
  .tv-card { position: absolute; top: 0; width: var(--tile-w); transition: transform var(--tv-quick) var(--tv-ease); transform-origin: center; }
  .tv-cards .tv-card { position: relative; flex: none; }
  .tv-img { position: relative; aspect-ratio: 16 / 9; border-radius: .9vw; background: #1c1c1e center / cover no-repeat; overflow: hidden; display: flex; align-items: flex-end;
    transition: box-shadow var(--tv-quick); }
  .tv-img::after { content: ""; position: absolute; inset: 0; background: linear-gradient(0deg, rgba(0, 0, 0, .72), rgba(0, 0, 0, 0) 55%); }
  .tv-img span { position: relative; z-index: 1; padding: .8vw .9vw; font-size: var(--tv-small); font-weight: 700; line-height: 1.2;
    display: -webkit-box; -webkit-line-clamp: 2; -webkit-box-orient: vertical; overflow: hidden; }
  .tv-bar { position: absolute; z-index: 1; left: .9vw; right: .9vw; bottom: .8vh; height: .5vh; border-radius: 1vh; background: rgba(255, 255, 255, .3); overflow: hidden; }
  .tv-bar i { display: block; height: 100%; background: #fff; }
  .tv-img:has(.tv-bar) span { padding-bottom: 2vh; }
  .active .tv-card.tv-focus { transform: scale(var(--tv-grow)); z-index: 1; }
  .active .tv-card.tv-focus .tv-img { box-shadow: var(--tv-ring), var(--tv-lift); }
  .tv-row:not(.active) { opacity: .6; }
  .tv-seasons { display: flex; gap: .7vw; margin: 0 var(--tv-x) 1.2vh; }
  .tv-pill { padding: 1.1vh 1.5vw; border-radius: 99vw; font-size: var(--tv-small); font-weight: 650; color: rgba(255, 255, 255, .7); transition: background .15s, color .15s, transform var(--tv-quick) var(--tv-ease); }
  .tv-pill.on { color: #fff; background: rgba(255, 255, 255, .16); }
  .active .tv-pill.tv-focus { background: #fff; color: #000; transform: scale(var(--tv-grow)); }
</style>
