<script>
  // Media on a TV: the title in focus fills the screen (its artwork edge to edge; its name, details and story, My List
  // and More info over it), and rows of large landscape tiles below. Search is the same screen with a box to type in
  // where the featured title would be. The remote starts on Play; Up from the card reaches the menu (onEdge). OK on a tile opens
  // the title (Play or Resume, a series' seasons and episodes); Continue watching plays straight away.
  import { onMount, tick, untrack } from "svelte";
  import { GENRES, byGenres, detailsFor, groupLibrary, hours, ownedMatch, seasonDetails } from "../../helpers/media.svelte.js";
  import { loadMyList, myList, onMyList, toggleMyList } from "../../helpers/media.svelte.js";
  import { tmdbDetails, tmdbList, tmdbSearch } from "../../helpers/media.svelte.js";
  import { fade, fly, scale } from "svelte/transition";
  import { cubicOut } from "svelte/easing";
  import { get } from "../../helpers/state.svelte.js";
  import { inApp, playInApp } from "../../helpers/state.svelte.js";
  import { dimForFilm } from "../../helpers/media.svelte.js";
  import { thumbURL } from "../../helpers/state.svelte.js";
  import Icon from "../common/Icon.svelte";
  import TvGet from "./TvGet.svelte";
  import TvQueue from "./TvQueue.svelte";
  import { party } from "./TvParty.svelte";
  import { post, ui } from "../../helpers/state.svelte.js";
  import { QUALITIES, availability, bySeason, lookSeason, pickAt, qualityName } from "../../helpers/media.svelte.js";
  import { resName } from "../../helpers/logic.js";
  import { bytes } from "../../helpers/logic.js";
  import { describe, norm } from "../../helpers/logic.js";
  import { arrived, downloadState, groupDownloads, onItsWay, timeLeft } from "../../helpers/logic.js";
  import { nextUp, placeLine } from "../../helpers/logic.js";

  let { filter = "all", active = true, onEdge = () => {} } = $props();
  // A title not on the NAS is shown with My List; Get (downloading it) is only on a title someone searched for:
  // recommendations never offer to download.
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
  let season = $state(0); // the season shown: its tab is lit, and the episodes are there
  let seasonEps = $state({}); // season -> its episodes from the film database (number -> name, still, story, aired)
  const episodes = $derived(seasonEps[season] || null);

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

  // Downloads on their way, as a row of their own with how far each has got: every few seconds while one moves,
  // every half minute otherwise. One arriving reloads the library, so it's there to play.
  let torrents = $state([]);
  async function checkDownloads() {
    if (!ui.me?.downloads) return;
    try {
      const next = (await get("api/torrents")).torrents || [];
      const came = arrived(torrents, next);
      torrents = next;
      if (came) load();
    } catch { /* tried again */ }
  }
  $effect(() => {
    if (!ui.me?.downloads) return;
    checkDownloads();
    let n = 0;
    const iv = setInterval(() => { n++; if (torrents.some((t) => onItsWay(t) && t.status !== 0) || n % 6 === 0) checkDownloads(); }, 5000);
    return () => clearInterval(iv);
  });
  const coming = $derived(groupDownloads(torrents).map((g) => ({ ...g, items: [], dl: g })));
  const QUEUE_CARD = { t: { key: "queue", title: "Queue", queue: true } }; // the end of the Downloading row
  const dlLine = (d) => {
    if (d.error) return "Stuck · open V-alt on the phone to see why";
    if (d.paused) return `Paused · ${Math.floor(d.progress * 100)}%`;
    return [`${Math.floor(d.progress * 100)}%`, d.count > 1 ? `${d.count} files` : "", timeLeft(d.eta) || "Starting"].filter(Boolean).join("  ·  ");
  };

  // Search: what's on the NAS by name first, then the film database's (those only to add to My List).
  let query = $state("");
  let found = $state([]);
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
  // Search on a TV: V-alt's own keyboard on the left (the remote spells; Android's keyboard never covers the screen),
  // and what's found as posters on the right, there as it's typed: what's on the NAS first. Before anything's typed,
  // what's popular. A keyboard plugged in or a phone's remote app types too.
  const KEYS = [..."abcdefghijklmnopqrstuvwxyz1234567890"].map((ch) => ({ ch, label: ch }))
    .concat([{ ch: " ", label: "Space", wide: true }, { ch: "del", label: "Delete", wide: true }, { ch: "clear", label: "Clear", wide: true }]);
  const KCOLS = 6;
  // A key's place: row and the columns it covers (the last row's three keys are two columns each).
  const keyAt = (i) => (i < 36 ? { r: Math.floor(i / KCOLS), c0: i % KCOLS, c1: i % KCOLS } : { r: 6, c0: (i - 36) * 2, c1: (i - 36) * 2 + 1 });
  const keyFor = (r, c) => (r < 6 ? r * KCOLS + c : 36 + Math.min(2, Math.floor(c / 2)));
  let sOn = $state("keys"); // where the remote is on Search: "keys" or "results"
  let sKey = $state(0), sRes = $state(0);
  let popular = $state([]);
  $effect(() => {
    if (filter !== "search" || popular.length) return;
    tmdbList("trending/all/week", "").then((xs) => { for (const x of xs) if (!infos[x.id]) infos[x.id] = x; popular = xs; }).catch(() => {});
  });
  const SCOLS = 5;
  const searchCards = $derived(query.trim().length >= 2
    ? [...ownMatches.map((t) => ({ t, own: true })), ...found.filter((x) => !ownedMatch(x, titles)).map((x) => ({ t: { ...extTitle(x), searched: true } }))]
    : popular.slice(0, 20).map((x) => ({ t: asTitle(x), own: !asTitle(x).ext })));
  $effect(() => { searchCards; untrack(() => { if (sRes >= searchCards.length) sRes = Math.max(0, searchCards.length - 1); if (!searchCards.length && sOn === "results") sOn = "keys"; }); });
  function press(k) {
    if (k.ch === "del") query = query.slice(0, -1);
    else if (k.ch === "clear") query = "";
    else if (query.length < 40) query += k.ch;
  }
  function searchKey(k) {
    if (sOn === "keys") {
      const { r, c0, c1 } = keyAt(sKey);
      if (k === "ArrowUp") { if (r === 0) onEdge(); else sKey = keyFor(r - 1, c0); }
      else if (k === "ArrowDown") { if (r < 6) sKey = keyFor(r + 1, c0); }
      else if (k === "ArrowLeft") { if (c0 > 0) sKey = keyFor(r, c0 - 1); }
      else if (k === "ArrowRight") { if (c1 < KCOLS - 1) sKey = keyFor(r, c1 + 1); else if (searchCards.length) { sOn = "results"; sRes = Math.min(searchCards.length - 1, Math.min(r, Math.ceil(searchCards.length / SCOLS) - 1) * SCOLS); } }
      else press(KEYS[sKey]);
      return;
    }
    const r = Math.floor(sRes / SCOLS), c = sRes % SCOLS, n = searchCards.length;
    if (k === "ArrowLeft") { if (c === 0) sOn = "keys"; else sRes--; }
    else if (k === "ArrowRight") { if (c < SCOLS - 1 && sRes < n - 1) sRes++; }
    else if (k === "ArrowUp") { if (r === 0) onEdge(); else sRes -= SCOLS; }
    else if (k === "ArrowDown") { if (sRes + SCOLS < n) sRes += SCOLS; else if (r < Math.ceil(n / SCOLS) - 1) sRes = n - 1; }
    else if (searchCards[sRes]) openTitle(searchCards[sRes].t);
  }
  const sFocus = $derived(sOn === "results" ? searchCards[sRes] : null);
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

  // ---- Genres, as other streaming apps have them ----
  // Home has a row of genres; OK on one opens its page: Films and Series tabs (where the genre has both), what's on
  // the NAS in it, then the film database's popular and best rated. Films and Series have the genres as chips along
  // the top; one chosen narrows the rows below to it.
  let genre = $state(null); // a genre's page, opened from Home: { g, kind }
  let chip = $state(null); // Films or Series narrowed to a genre, or null for all of them
  const gNow = $derived(genre ? genre : chip && (filter === "movie" || filter === "tv") ? { g: chip, kind: filter } : null);
  let gLists = $state({ key: "", popular: [], best: [] });
  $effect(() => {
    const n = gNow;
    if (!n) return;
    const key = n.kind + ":" + n.g.name;
    untrack(() => {
      if (gLists.key === key) return;
      gLists = { key, popular: [], best: [] };
      Promise.all([byGenres(n.kind, [n.g]), byGenres(n.kind, [n.g], true)]).then(([popular, best]) => {
        if (gLists.key !== key) return;
        for (const x of [...popular, ...best]) if (!infos[x.id]) infos[x.id] = x;
        gLists = { key, popular, best };
      }).catch(() => {});
      // What's here, with its genres from the film database, to sort it into them.
      for (const t of titles.filter((t) => t.kind === n.kind && !infos[t.key]?.genres)) detailsFor(t).then((d) => { if (d) infos[t.key] = d; }).catch(() => {});
    });
  });
  const inGenre = (t, n) => (infos[t.key]?.genres || []).includes(n.g[n.kind]);
  const genreRows = (n) => [
    { name: "On your NAS", kind: "poster", cards: titles.filter((t) => t.kind === n.kind && inGenre(t, n)).map((t) => ({ t })) },
    { name: "Popular", kind: "poster", cards: gLists.popular.map((x) => ({ t: asTitle(x) })) },
    { name: "Top rated", kind: "poster", cards: gLists.best.map((x) => ({ t: asTitle(x) })) },
  ];
  const genreCards = GENRES.map((g) => ({ t: { key: "genre:" + g.name, genre: g, title: g.name } }));
  const chipCards = (kind) => [{ t: { key: "chip:all", chip: null, title: "All" } }, ...GENRES.filter((g) => g[kind]).map((g) => ({ t: { key: "chip:" + g.name, chip: g, title: g.name } }))];
  const tabCards = (g) => [["movie", "Films"], ["tv", "Series"]].filter(([k]) => g[k]).map(([k, name]) => ({ t: { key: "tab:" + k, tab: k, title: name } }));
  const isTitle = (c) => !!c && !c.t.genre && !c.t.tab && !("chip" in c.t) && !c.t.queue;
  const rows = $derived((filter === "search" ? [
    { name: "On your NAS", kind: "wide", cards: ownMatches.map((t) => ({ t })) },
    { name: "More titles", kind: "wide", cards: found.filter((x) => !ownedMatch(x, titles)).map((x) => ({ t: { ...extTitle(x), searched: true } })) },
  ] : filter === "list" ? [
    { name: "My List", kind: "wide", cards: listed.map((t) => ({ t })) },
  ] : filter === "library" ? [
    // Everything on the NAS, and what's coming.
    resume.length && { name: "Continue watching", kind: "cw", cards: resume.map((r) => ({ t: r.t, it: r.it, p: r.p })) },
    coming.length && { name: "Downloading", kind: "wide", cards: [...coming.map((t) => ({ t })), QUEUE_CARD] },
    { name: "Recently added", kind: "wide", cards: titles.slice(0, 16).map((t) => ({ t })) },
    { name: "Films", kind: "poster", cards: titles.filter((t) => t.kind === "movie").map((t) => ({ t })) },
    { name: "Series", kind: "poster", cards: titles.filter((t) => t.kind === "tv").map((t) => ({ t })) },
  ] : filter === "all" && genre ? [
    tabCards(genre.g).length > 1 && { name: genre.g.name, kind: "chips", cards: tabCards(genre.g) },
    ...genreRows(genre),
  ] : filter === "all" ? [
    // Home: what's under way and saved, what's out there, and one row of what's on the NAS (the Library has the rest).
    resume.length && { name: "Continue watching", kind: "cw", cards: resume.map((r) => ({ t: r.t, it: r.it, p: r.p })) },
    coming.length && { name: "Downloading", kind: "wide", cards: [...coming.map((t) => ({ t })), QUEUE_CARD] },
    listed.length && { name: "My List", kind: "wide", cards: listed.map((t) => ({ t })) },
    recRows[0] && { name: "Top 10 this week", kind: "top", cards: recRows[0].cards.slice(0, 10) },
    { name: "Genres", kind: "genre", cards: genreCards },
    { name: "On your NAS", kind: "poster", cards: titles.slice(0, 20).map((t) => ({ t })) },
    ...recRows.slice(1).map((r, k) => ({ ...r, kind: k % 2 ? "poster" : "wide" })),
  ] : [
    { name: "Genres", kind: "chips", cards: chipCards(filter) },
    ...(chip ? genreRows({ g: chip, kind: filter }) : []),
    !chip && resume.filter((r) => kindOK(r.t)).length && { name: "Continue watching", kind: "cw", cards: resume.filter((r) => kindOK(r.t)).map((r) => ({ t: r.t, it: r.it, p: r.p })) },
    !chip && recRows[0],
    !chip && { name: filter === "movie" ? "Your films" : "Your series", cards: titles.filter((t) => t.kind === filter).map((t) => ({ t })) },
    ...(chip ? [] : recRows.slice(1)),
  ]).filter((r) => r && r.cards.length).map((r) => ({ kind: "wide", ...r })));
  // Each kind of row: its tiles' width and step (vw) and the row's height (vh). Rows sit one under another.
  const ROW = { chips: { w: 9.6, step: 10.4, h: 16 }, genre: { w: 14, step: 15.2, h: 25 }, wide: { w: 17.2, step: 18.6, h: 34 }, cw: { w: 23.6, step: 25, h: 41 }, poster: { w: 10.4, step: 11.6, h: 42 }, top: { w: 15.2, step: 16.4, h: 42 } };
  const rowTop = $derived(rows.reduce((a, r) => [...a, a.at(-1) + ROW[r.kind].h], [0]));
  // A different set of rows: from the top.
  $effect(() => { filter; row = -1; col = 0; heroCol = 1; page = null; untrack(() => { genre = null; chip = null; }); });
  // What the card shows: on its buttons, the title featured (what's under way, or the newest); on a tile, that tile's.
  // The top card: recommendations (what's trending, and not on the NAS yet), gone through with
  // left and right; where there are none, what's first in the rows.
  let rotate = $state(0);
  const billboard = $derived(filter === "search" || gNow ? [] : (recRows[0]?.cards || []).filter((c) => c.t.ext).slice(0, 10));
  const featured = $derived(billboard.length ? billboard[rotate % billboard.length] : filter === "library" && titles[0] ? { t: titles[0] } : rows.flatMap((r) => r.cards).find(isTitle) || null);
  // The billboard moves on by itself while the remote rests on it.
  $effect(() => {
    if (!active || page || row >= 0 || billboard.length < 2) return;
    rotate;
    const id = setTimeout(() => { rotate = (rotate + 1) % billboard.length; }, 9000);
    return () => clearTimeout(id);
  });
  // A title's own lettering for the card over the rows, once the remote rests on it.
  let logos = $state({});
  $effect(() => {
    const t = shownFocus?.t, i = t && (t.ext || infos[t.key]);
    if (!i?.id || t.key in untrack(() => logos)) return;
    tmdbDetails(i).then((d) => { logos[t.key] = d?.logo || ""; }).catch(() => { logos[t.key] = ""; });
  });
  // Deep in the rows or a title's lower parts, the menu steps out of the way.


  const onCard = $derived(row < 0 && billboard.length > 0);
  const focused = $derived(page ? { t: page } : filter === "search" ? sFocus : (row < 0 || !active) && featured ? featured : rows[Math.max(0, row)]?.cards[Math.min(col, (rows[Math.max(0, row)]?.cards.length || 1) - 1)]);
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
  // On a genre, a chip or a tab, the picture behind is the genre's first title.
  const heroPic = $derived(info?.backdrop || (shownFocus && !isTitle(shownFocus) && gNow ? rows.flatMap((r) => r.cards).filter(isTitle).map((c) => (infos[c.t.key] || c.t.ext)?.backdrop).find(Boolean) : "") || "");

  // Details for what's on screen, a few at a time; each title's once.
  const asked = new Set();
  function want(t) {
    if (!t || t.ext || !t.kind || asked.has(t.key)) return;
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



  // ---- A title ----
  const seasonsOf = (t) => [...new Set(t.items.map((it) => it.season || 0))];
  const next = $derived.by(() => {
    if (!page || page.ext || !page.items.length) return null;
    if (page.kind === "movie") return { it: page.items[0], p: progOf(page.items[0].path) };
    const it = nextUp(page.items, progOf);
    return { it, p: progOf(it.path) };
  });
  // A series' episode to go on with.
  const nextOf = (t) => nextUp(t.items, progOf);
  // A title page's more: running time, genres, who's in it, and titles like it.
  let more = $state(null); // null while it's asked for; {} when there's nothing
  $effect(() => {
    const t = page, i = t && (t.ext || infos[t.key]);
    more = null;
    if (!i?.id) { if (t) more = {}; return; }
    tmdbDetails(i).then((d) => { if (page === t) more = d || {}; }).catch(() => { if (page === t) more = {}; });
  });
  const similar = $derived((more?.similar || []).map((x) => asTitle(x)).filter((t) => t.key !== page?.key).slice(0, 15));
  // The buttons: Play (or Resume), Start over when it's under way, and My List.
  const listItem = $derived.by(() => {
    if (!page) return null;
    if (page.ext) return page.ext;
    const i = infos[page.key];
    return i?.id ? { id: i.id, kind: page.kind, title: i.title || page.title, year: i.year || page.year, poster: i.poster || "" } : null;
  });
  const pageDl = $derived(page?.dl ? (coming.find((g) => g.key === page.key)?.dl ?? { ...page.dl, progress: 1, done: true }) : null);

  // ---- Getting, on the page itself ----
  // A film or series someone searched for, or a series already here (for the episodes it's missing): what can come
  // is looked for as the page opens, and the page shows it in place: a film's one Get button, which becomes its
  // progress and then Play; a series' real seasons and episodes, each with what it is: Play, Get and its size,
  // Downloading, or when it comes out. A film's Download opens its choices (TvGet: qualities with their sizes, Down for each download); a series' cards show quality and size, set by the quality button.
  // Anime numbers its episodes its own way, so it keeps the panel of choices (TvGet).
  const today = new Date().toISOString().slice(0, 10);
  const getInfo = $derived(page ? page.ext || (infos[page.key]?.id ? infos[page.key] : null) : null);
  const getsHere = $derived(!!page && !!ui.me?.downloads && !!getInfo && !more?.anime && (page.ext ? !!page.searched || !!ui.me?.getEverywhere : page.kind === "tv"));
  const animeGet = $derived(!!page?.ext && (!!page.searched || !!ui.me?.getEverywhere) && !!ui.me?.downloads && !!more?.anime);
  // A series here already: looked for only when the season shown is missing an episode that's out.
  const missingHere = $derived(page && !page.ext && page.kind === "tv"
    ? Object.entries(seasonEps).some(([sn, m]) => m && [...m].some(([n, e]) => e.aired && e.aired <= today && !page.items.some((it) => (it.season || 0) === +sn && it.episode === n))) : false);
  let avail = $state(null);
  $effect(() => {
    const info = getInfo, go = getsHere && (page.ext || missingHere);
    if (!go) { if (!getsHere) avail = null; return; }
    untrack(() => { avail = availability(info); });
  });
  // A series: the season on screen is also looked for by itself, where most of its downloads are found.
  $effect(() => {
    const a = avail, s = season, info = getInfo;
    if (a && info && page?.kind === "tv" && s > 0) untrack(() => lookSeason(a, { ...info, title: info.title || page.title }, s));
  });
  let quality = $state(localStorage.getItem("valt-tv-quality") || "1080p");
  const qualitiesHere = $derived(avail?.group ? QUALITIES.filter((r) => avail.group.versions.some((v) => v.d.res === r)) : []);
  function nextQuality() {
    const qs = qualitiesHere.length ? qualitiesHere : QUALITIES;
    quality = qs[(qs.indexOf(quality) + 1) % qs.length];
    localStorage.setItem("valt-tv-quality", quality);
  }
  const looking = $derived(avail?.state === "looking");
  const releases = $derived(page?.kind === "tv" && avail?.group ? bySeason(avail.group) : null);

  // What's downloading for this title, from the download list.
  const titleNorm = $derived(page ? norm(getInfo?.title || page.title) : "");
  const mine = $derived(page ? torrents.filter((t) => (t.kind || "movie") === page.kind).map((t) => ({ t, d: describe(t.name) })).filter((x) => norm(x.d.title) === titleNorm) : []);
  // Pressed, and not on the download list yet: "film", "s2" (a whole season) or "s2e4".
  let taken = $state({});
  let notice = $state("");
  async function take(v, key) {
    if (!v || taken[key]) return;
    taken[key] = "starting";
    try {
      const r = await post("api/torrent-search/get", { link: v.r.link, kind: page.kind });
      taken[key] = r.duplicate ? "already" : "started";
      checkDownloads();
    } catch (err) {
      delete taken[key];
      notice = err.message || "That didn't start. Try again.";
      setTimeout(() => (notice = ""), 5000);
    }
  }

  // A film: one button.
  const filmPick = $derived(page?.kind === "movie" && avail?.group ? pickAt(avail.group.versions, quality) : null);
  const filmDl = $derived(page?.kind === "movie" && mine.length ? downloadState(mine.map((x) => x.t)) : null);
  const filmState = $derived(!page || page.kind !== "movie" ? "" : filmDl ? (filmDl.progress >= 1 ? "done" : "downloading") : taken.film ? "starting"
    : looking && !filmPick ? "looking" : filmPick ? "get" : avail ? "none" : "");

  // A series: its seasons (the film database's, what's here, and what can come) and the season's episodes.
  const seasonList = $derived.by(() => {
    if (!page || page.kind !== "tv") return [];
    const s = new Set(page.items.map((it) => it.season || 0));
    for (let n = 1; n <= (more?.seasons || 0); n++) s.add(n);
    for (const k of releases?.keys() || []) if (k > 0) s.add(k);
    if (s.size > 1) s.delete(0);
    return [...s].sort((a, b) => a - b);
  });
  $effect(() => {
    if (page?.kind === "tv" && seasonList.length && !seasonList.includes(season)) season = page.ext ? seasonList[0] : seasonList.at(-1);
  });
  const epDl = (sn, n) => {
    const l = mine.filter((x) => x.d.season === sn && (x.d.episode === n || x.d.episode == null));
    return l.length ? downloadState(l.map((x) => x.t)) : null;
  };
  // Every season's episodes in one line, season after season: the season tabs say where in it the remote is.
  // A season with none to show yet has one card saying so.
  function seasonCards(sn) {
    const own = page.items.filter((it) => (it.season || 0) === sn);
    const eps = seasonEps[sn];
    const rel = releases?.get(sn);
    const nums = new Set([...(eps ? eps.keys() : []), ...own.map((it) => it.episode).filter((n) => n != null), ...(eps?.size ? [] : rel?.eps.keys() || [])]);
    const out = [...nums].sort((a, b) => a - b).map((n) => {
      const it = own.find((x) => x.episode === n) || null;
      const tm = eps?.get(n) || null;
      return { key: `s${sn}e${n}`, s: sn, n, it, tm, pick: !it && rel?.eps.get(n) ? pickAt(rel.eps.get(n), quality) : null, dl: it ? null : epDl(sn, n),
        taken: taken[`s${sn}e${n}`] || taken[`s${sn}`], future: !!tm && (!tm.aired || tm.aired > today) };
    });
    for (const it of own) if (it.episode == null) out.push({ key: it.path, s: sn, n: null, it });
    if (!out.length) out.push({ key: `s${sn}-none`, s: sn, none: true, waiting: !(sn in seasonEps) || looking });
    return out;
  }
  const epCards = $derived(page?.kind === "tv" ? seasonList.flatMap((sn) => seasonCards(sn)) : []);
  // The whole season at once: its season download where there is one, or each missing episode's.
  const seasonGet = $derived.by(() => {
    if (!getsHere || page?.kind !== "tv" || !releases) return null;
    const want = epCards.filter((c) => c.s === season && c.n != null && !c.it && !c.future && !c.dl && !c.taken);
    if (!want.length) return null;
    const packs = releases.get(season)?.packs || [];
    const pack = want.length > 1 && packs.length ? pickAt(packs, quality) : null;
    if (pack) return { pack, size: pack.r.size || 0, label: page.ext && !page.items.length ? `Download season ${season}` : `Get the rest` };
    const each = want.filter((c) => c.pick);
    if (each.length < 2) return null;
    return { each, size: each.reduce((n, c) => n + (c.pick.r.size || 0), 0), label: `Get ${each.length} episodes` };
  });
  // A season's download, or an episode's: its downloads shown first (TvGet), by quality with their sizes.
  function choose(list, label, key) {
    if (!list?.length) return;
    getting = { ...getInfo, kind: "tv", title: getInfo.title || page.title, versions: list, label, key };
  }
  function getSeason() {
    const g = seasonGet;
    if (!g) return;
    if (g.pack) choose(releases.get(season)?.packs, `Season ${season}`, `s${season}`);
    else for (const c of g.each) take(c.pick, `s${season}e${c.n}`);
  }
  // A title that's arrived: its page becomes the one on the NAS, to play.
  $effect(() => {
    if (!page?.ext) return;
    const o = ownedMatch(page.ext, titles);
    if (o) untrack(() => { page = o; want(o); });
  });
  $effect(() => { page; untrack(() => { taken = {}; notice = ""; }); });

  const acts = $derived(page ? [
    ...(animeGet ? ["get"] : []),
    ...(getsHere && page.kind === "movie" && page.ext ? ["film"] : []),
    ...(seasonGet && !page.items.length ? ["season"] : []),
    ...(page.ext || !page.items.length ? [] : ["play"]),
    ...(page.ext || !page.items.length || !ui.me?.media ? [] : ["together"]),
    ...(seasonGet && page.items.length ? ["season"] : []),
    ...(!page.ext && next?.p?.resumeAt ? ["again"] : []),
    ...(getsHere && seasonGet && qualitiesHere.length > 1 ? ["quality"] : []),
    ...(listItem ? ["list"] : []),
  ] : []);
  // The parts of a title page, top to bottom: the buttons, the seasons, the episodes, titles like it.
  const parts = $derived(page ? [acts.length, seasonList.length > 1 ? seasonList.length : 0, epCards.length, similar.length] : []);
  // The page slides up from its picture and buttons to the episodes, and on to titles like it; the picture stays.
  const lift = $derived(!page || part === 0 ? 0 : part === 3 && (parts[1] || parts[2]) ? -112 : -70);
  // The episode the line of episodes starts at: the one the remote is on, or the season's first (where it's up to).
  const railAt = $derived.by(() => {
    if (part === 2) return spot;
    const i = epCards.findIndex((c) => c.it && c.it === next?.it && c.s === season);
    return i >= 0 ? i : Math.max(0, epCards.findIndex((c) => c.s === season));
  });
  // Episodes arriving from the film database (a season before this one, say) keep the remote on its episode.
  let epKey = "";
  $effect(() => {
    const cs = epCards;
    untrack(() => { if (part === 2 && epKey) { const i = cs.findIndex((c) => c.key === epKey); if (i >= 0) spot = i; } });
  });

  let getting = $state(null), getter = $state(); // Get, open over a title page
  // The Queue, open over everything: reached from the card at the end of the Downloading row.
  let queueing = $state(false), queuer = $state();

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
  // Each season's episodes, the one shown first.
  $effect(() => { page; untrack(() => (seasonEps = {})); });
  $effect(() => {
    if (page?.kind !== "tv" || !getInfo) return;
    const i = getInfo, list = seasonList, sn0 = season;
    untrack(() => {
      for (const sn of [sn0, ...list.filter((x) => x !== sn0)].filter((x) => x > 0 && !(x in seasonEps)).slice(0, 40))
        seasonDetails(i, sn).then((m) => { if (getInfo === i) seasonEps[sn] = m || new Map(); }).catch(() => { if (getInfo === i) seasonEps[sn] = new Map(); });
    });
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
    const ep = t.kind === "tv" ? seasonEps[it.season]?.get(it.episode) : null;
    return { path: it.path, name: it.name, subtitle: it.subtitle, title: t.title, detail: t.kind === "tv" ? [label(it), ep?.name].filter(Boolean).join(" · ") : t.year,
      still: ep?.still || (t.kind === "tv" ? thumbURL(it.path, it.mtime) : "") };
  }

  // ---- The remote ----
  function onKey(ev) {
    const k = ev.key;
    if (!active) return;
    if (queueing) {
      if (["ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight", "Enter", " "].includes(k)) { ev.preventDefault(); ev.stopImmediatePropagation(); queuer?.key(k); }
      return;
    }
    if (!page && filter === "search" && !getting && (k.length === 1 || k === "Backspace")) {
      ev.preventDefault(); ev.stopImmediatePropagation();
      if (k === "Backspace") query = query.slice(0, -1); else if (query.length < 40) query += k.toLowerCase();
      return;
    }
    if (!["ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight", "Enter", " "].includes(k)) return;
    ev.preventDefault();
    ev.stopImmediatePropagation();
    if (getting) getter?.key(k);
    else if (page) titleKey(k);
    else if (filter === "search") searchKey(k);
    else homeKey(k);
  }
  // Back: a title open closes to its rows; otherwise it's the rail's (says whether it did something).
  export function back() {
    if (queueing) return queuer?.back() ?? ((queueing = false), true);
    if (getting) { getting = null; return true; }
    if (page) { history.back(); return true; }
    if (genre) { const g = genre.g.name; genre = null; row = Math.max(0, rows.findIndex((r) => r.kind === "genre")); col = Math.max(0, GENRES.findIndex((x) => x.name === g)); return true; }
    return false;
  }
  function homeKey(k) {
    if (row < 0) {
      const n = billboard.length;
      if (!n) { if (k === "ArrowDown" && rows.length) row = 0; else if (k === "ArrowUp") onEdge(); return; }
      // The buttons are More info then My List; beyond them, the previous and next title.
      if (k === "ArrowLeft") { if (heroCol === 0) heroCol = 1; else { rotate = (rotate - 1 + n) % n; heroCol = 1; } }
      else if (k === "ArrowRight") { if (heroCol === 1) heroCol = 0; else { rotate = (rotate + 1) % n; heroCol = 1; } }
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
      if (c.t.genre) { genre = { g: c.t.genre, kind: c.t.genre.movie ? "movie" : "tv" }; row = 0; col = 0; for (const k in cols) delete cols[k]; }
      else if (c.t.tab) genre = { ...genre, kind: c.t.tab };
      else if ("chip" in c.t) chip = c.t.chip;
      else if (c.t.queue) queueing = true;
      else if (c.it && c.p) play(c.t, c.it); // Continue watching: straight back in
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
        const at = railAt; // where the line of episodes is, worked out before the remote moves
        part = p;
        spot = p === 1 ? Math.max(0, seasonList.indexOf(season)) : p === 2 ? at : 0;
        if (p === 2) epKey = epCards[spot]?.key || "";
      }
    } else if (k === "ArrowLeft" || k === "ArrowRight") {
      spot = Math.max(0, Math.min(n(part) - 1, spot + (k === "ArrowLeft" ? -1 : 1)));
      if (part === 1) season = seasonList[spot];
      if (part === 2 && epCards[spot]) { season = epCards[spot].s; epKey = epCards[spot].key; }
    } else if (part === 0) {
      const a = acts[spot];
      if (a === "get") getting = page.ext;
      // A film's Download shows the choices (its qualities, and Down for each one's downloads) before anything starts.
      else if (a === "film") { if (filmState === "get") getting = { ...getInfo, kind: "movie", title: getInfo.title || page.title }; }
      else if (a === "season") getSeason();
      else if (a === "quality") nextQuality();
      else if (a === "play") play(page, next.it);
      else if (a === "again") play(page, next.it, 0);
      else if (a === "list") toggleMyList(listItem);
      else if (a === "together") {
        // Watch together: what Play would play (the episode it's up to, for a series).
        const it = next?.it || page.items[0], i = infos[page.key];
        // And the episode after it, offered to everyone at the end (Next episode together).
        const nx = page.kind === "tv" ? page.items[page.items.indexOf(it) + 1] : null;
        party.picking = { path: it.path, title: page.kind === "tv" ? `${i?.title || page.title} · ${label(it)}` : i?.title || page.title, backdrop: i?.backdrop || "",
          next: nx ? { path: nx.path, title: `${i?.title || page.title} · ${label(nx)}` } : null };
      }
    }
    else if (part === 2) {
      const c = epCards[spot];
      if (c?.it) play(page, c.it);
      else if (c?.pick && !c.dl && !c.taken && getsHere) choose(releases?.get(c.s)?.eps.get(c.n), `Season ${c.s} · Episode ${c.n}`, `s${c.s}e${c.n}`);
    }
    else if (part === 3 && similar[spot]) openTitle(similar[spot]);
    scrollRow();
  }

  // The focused card in view: its row slides along, and the rows slide up.
  let rowsEl = $state(), simEl = $state();
  async function scrollRow() {
    await tick();
    if (page) { for (const el of [simEl]) el?.querySelector(".tv-focus")?.scrollIntoView({ block: "nearest", inline: "center", behavior: "instant" }); return; }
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

  // What an episode says beside its number, and how: [words, "get" | "going" | "soon" | ""].
  const day = (d) => new Date(d).toLocaleDateString(undefined, { day: "numeric", month: "short" });
  function epNote(c) {
    const mins = c.tm?.runtime ? `${c.tm.runtime} min` : "";
    if (c.it) {
      const p = progOf(c.it.path);
      return p?.watched ? [placeLine(p), "soon"] : p?.resumeAt ? [placeLine(p), ""] : [mins, ""];
    }
    if (c.dl) return [c.dl.progress >= 1 ? "Downloaded" : `Downloading ${Math.floor(c.dl.progress * 100)}%`, "going"];
    if (c.taken) return ["Starting…", "going"];
    if (c.future) return [c.tm?.aired ? `Out ${day(c.tm.aired)}` : "Coming soon", "soon"];
    if (!getsHere) return [mins, ""];
    if (c.pick) return [[qualityName(c.pick.d.res), c.pick.r.size ? bytes(c.pick.r.size) : ""].filter(Boolean).join(" · "), "get"];
    return [looking ? "Finding…" : "Not available yet", "soon"];
  }
  const pct = (p) => (p && p.duration ? Math.min(100, (p.position / p.duration) * 100) : 0);
  const meta = (t, i) => [i?.year || t.year, i?.rating ? `★ ${i.rating.toFixed(1)}` : "", t.kind === "tv" && !t.ext ? (seasonsOf(t).length > 1 ? `${seasonsOf(t).length} seasons` : `${t.items.length} ${t.items.length === 1 ? "episode" : "episodes"}`) : ""].filter(Boolean).join("  ·  ");
</script>

<div class="tv-app" class:active>

  {#if !page && filter === "search"}
    {@const bg = shownFocus ? (infos[shownFocus.t.key] || shownFocus.t.ext)?.backdrop : ""}
    <section class="ts">
      {#key bg}<div class="ts-bg" style:background-image={bg ? `url("${bg}")` : "none"} in:fade={{ duration: 400 }} out:fade={{ duration: 400 }}></div>{/key}
      <div class="ts-shade"></div>
      <div class="ts-left">
        <p class="ts-query" class:ts-ph={!query}>{query || "Search"}<i class="ts-caret"></i></p>
        <div class="ts-keys">
          {#each KEYS as key, ki (ki)}
            <span class="ts-key" class:wide={key.wide} class:tv-focus={active && sOn === "keys" && sKey === ki}>{key.label}</span>
          {/each}
        </div>
      </div>
      <div class="ts-right">
        <h2 class="ts-head">{query.trim().length >= 2 ? (searchCards.length ? "Top results" : `Nothing called “${query.trim()}”`) : "Popular now"}</h2>
        <div class="ts-grid" style:transform="translate3d(0, {-Math.max(0, Math.floor(sRes / SCOLS) - 1) * 21.4}vw, 0)">
          {#each searchCards as c, ci (c.t.key)}
            {@const x = infos[c.t.key] || c.t.ext}
            <div class="tv-card ts-card" class:tv-focus={active && sOn === "results" && sRes === ci}>
              <div class="tv-img tall tv-sheen" style:background-image={x?.poster ? `url("${x.poster}")` : "none"}>
                {#if !x?.poster}<span class="tv-noart">{x?.title || c.t.title}</span>{/if}
                {#if c.own}<em class="ts-own">On your NAS</em>{/if}
              </div>
              <p class="tv-name">{x?.title || c.t.title}</p>
              <p class="tv-sub">{[x?.year || c.t.year, c.t.kind === "tv" ? "Series" : "Film"].filter(Boolean).join("  ·  ")}</p>
            </div>
          {/each}
        </div>
      </div>
    </section>
  {:else if !page}
    {@const t = shownFocus?.t}
    <section class="tv-hero">
      {#key heroPic}
        <div class="tv-hero-img" style:background-image={heroPic ? `url("${heroPic}")` : "none"} in:fade={{ duration: 420 }} out:fade={{ duration: 420 }}></div>
      {/key}
      <div class="tv-hero-shade"></div>
      {#if billboard.length > 1 && (row < 0 || !active)}
        <div class="tv-dots">{#each billboard as _, i (i)}<i class:on={i === rotate % billboard.length}>{#if i === rotate % billboard.length && onCard}<b></b>{/if}</i>{/each}</div>
      {/if}
      {#key t?.key}
      <div class="tv-hero-text" in:fly={{ y: 18, duration: 380, delay: 60, easing: cubicOut }}>
        {#if t && !isTitle(shownFocus)}
          <!-- On a genre, a chip or a tab: where you are, in big letters. -->
          <p class="tv-kind">{genre || t.genre ? "Genre" : filter === "tv" ? "Series" : "Films"}</p>
          <h1>{genre ? genre.g.name : t.genre ? t.genre.name : chip?.name || "All genres"}</h1>
          {#if genre}<p class="tv-meta">{genre.kind === "tv" ? "Series" : "Films"}</p>{/if}
        {:else if t}
          {#if t.dl || shownFocus.p}<p class="tv-kind">{t.dl ? "Downloading" : "Continue watching"}</p>{/if}
          {#if logos[t.key]}<img class="tv-logo home" src={logos[t.key]} alt="" />{/if}
          <h1 class:gone={!!logos[t.key]} class:wait={!!(t.ext || info)?.id && !(t.key in logos)}>{info?.title || t.title}</h1>
          <p class="tv-meta">{[meta(t, info), shownFocus.it && t.kind === "tv" ? label(shownFocus.it) : ""].filter(Boolean).join("  ·  ")}</p>
          {#if t.dl}<p class="tv-resume"><span class="tv-resume-bar"><i style:width="{Math.max(2, t.dl.progress * 100)}%"></i></span>{dlLine(t.dl)}</p>{/if}
          {#if shownFocus.p}<p class="tv-resume"><span class="tv-resume-bar"><i style:width="{pct(shownFocus.p)}%"></i></span>{Math.max(1, Math.round((shownFocus.p.duration - shownFocus.p.position) / 60))} min left</p>{/if}
          {#if info?.overview}<p class="tv-about short">{info.overview}</p>{/if}
          {#if t.ext && (row < 0 || !active)}
            <div class="tv-actions">
              <span class="tv-btn main" class:tv-focus={onCard && heroCol === 1}><Icon name="info" />More info</span>
              <span class="tv-btn tv-round" class:tv-focus={onCard && heroCol === 0}><Icon name={onMyList(t.ext.id) ? "check" : "plus"} /><em>{onMyList(t.ext.id) ? "On My List" : "My List"}</em></span>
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
      <div class="tv-track" style:transform="translate3d(0, {-rowTop[Math.max(0, row)] * 0.5625}vw, 0)">
        {#each rows as r, ri (r.name)}
          {#if ri >= Math.max(0, row) - 1 && ri <= Math.max(0, row) + 2}
            {@const c0 = ri === row ? col : cols[ri] ?? 0}
            {@const m = ROW[r.kind]}
            <section class="tv-row k-{r.kind}" class:active={ri === row} style:top="{rowTop[ri] * 0.5625}vw" style:height="{m.h * 0.5625}vw">
              {#if !(genre && r.kind === "chips")}<h2>{r.name}</h2>{/if}
              <div class="tv-strip" style:transform="translate3d({-Math.max(0, c0 - 1) * m.step}vw, 0, 0)">
                {#each r.cards as c, ci (c.t.key + (c.it?.path || ""))}
                  {#if ci >= c0 - 3 && ci <= c0 + (r.kind === "poster" ? 10 : r.kind === "chips" ? 12 : 7)}
                    {#if r.kind === "chips" || r.kind === "genre"}
                    {@const on = "chip" in c.t ? (chip?.name ?? "") === (c.t.chip?.name ?? "") : c.t.tab ? c.t.tab === genre?.kind : false}
                    <div class={r.kind === "chips" ? "tv-chip" : `tv-genre g${ci % 8}`} class:on class:tv-focus={ri === row && ci === col} style:left="{ci * m.step}vw" style:width="{m.w}vw"><span>{c.t.title}</span></div>
                    {:else}
                    {@const i = infos[c.t.key]}
                    {@const tall = r.kind === "poster" || r.kind === "top"}
                    {@const pic = tall ? i?.poster || i?.backdrop : i?.backdrop ? i.backdrop.replace("/w1280/", r.kind === "cw" ? "/w780/" : "/w300/") : i?.poster}
                    <div class="tv-card" class:tv-focus={ri === row && ci === col} style:left="{ci * m.step}vw" style:width="{m.w}vw">
                      {#if r.kind === "top"}<b class="tv-rank">{ci + 1}</b>{/if}
                      <div class="tv-img tv-sheen" class:tall style:background-image={pic ? `url("${pic}")` : "none"}>
                        {#if c.t.queue}<span class="tv-noart tv-queue-card">Queue<small>Downloads · conversions</small></span>
                        {:else if !pic}<span class="tv-noart">{i?.title || c.t.title}</span>{/if}
                        {#if c.p}<div class="tv-bar"><i style:width="{pct(c.p)}%"></i></div>{/if}
                        {#if c.t.dl}<em class="tv-dl">{Math.floor(c.t.dl.progress * 100)}%</em><div class="tv-bar dl"><i style:width="{Math.max(2, c.t.dl.progress * 100)}%"></i></div>{/if}
                      </div>
                      {#if r.kind !== "top"}
                        <p class="tv-name">{i?.title || c.t.title}</p>
                        {#if r.kind === "cw" && c.p}<p class="tv-sub">{[c.it && c.t.kind === "tv" ? label(c.it) : "", `${Math.max(1, Math.round((c.p.duration - c.p.position) / 60))} min left`].filter(Boolean).join("  ·  ")}</p>{/if}
                      {/if}
                    </div>
                    {/if}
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
    {@const backdrop = i?.backdrop || page.ext?.backdrop}
    <!-- A title: its picture fills the screen and stays; over it the name (its own lettering where the film database
         has it), the story and the buttons; under them every episode in one line, the seasons as tabs over it, then titles
         like it. Down slides the page up to the episodes, the picture darkening behind them. -->
    <div class="tv-backdrop" style:background-image={backdrop ? `url("${backdrop}")` : "none"}><i class:on={part > 0}></i></div>
    <div class="tv-topfade" class:on={part > 0}></div>
    <div class="tv-page" style:transform="translate3d(0, {lift}vh, 0)">
    <section class="tv-title" class:away={part > 0} class:solo={!parts[1] && !epCards.length && !similar.length} in:scale={{ start: 0.97, duration: 320, easing: cubicOut }}>
      <div class="tv-hero-text">
        {#if page.ext || pageDl}<p class="tv-kind">{page.ext ? "Not on your NAS" : pageDl.done ? "Downloaded" : "Downloading"}</p>{/if}
        {#if more?.logo}<img class="tv-logo" src={more.logo} alt="" />{/if}
        <h1 class:gone={!!more?.logo} class:wait={more === null}>{i?.title || page.title}</h1>
        <p class="tv-meta">{facts}</p>
        {#if i?.overview || page.ext?.overview}<p class="tv-about">{i?.overview || page.ext.overview}</p>{/if}
        {#if pageDl}<p class="tv-resume"><span class="tv-resume-bar"><i style:width="{Math.max(2, pageDl.progress * 100)}%"></i></span>{pageDl.done ? "Done. It's in Films & Series." : dlLine(pageDl)}</p>{/if}
        <div class="tv-actions">
          {#each acts as a, ai (a)}
            {#if a === "quality"}
              {@const q = page.kind === "movie" && filmPick ? filmPick.d.res : quality}
              <span class="tv-btn tv-round q" class:tv-focus={part === 0 && spot === ai}><b>{q === "1080p" ? "FHD" : q === "720p" ? "HD" : q}</b><em>{qualityName(q)}{page.kind === "movie" && filmPick?.r.size ? ` · ${bytes(filmPick.r.size)}` : ""}</em></span>
            {:else if a === "together"}
              <span class="tv-btn tv-round" class:tv-focus={part === 0 && spot === ai}><Icon name="users" /><em>Watch together</em></span>
            {:else if a === "list" || a === "again"}
              {@const on = a === "list" && onMyList(listItem.id)}
              <span class="tv-btn tv-round" class:tv-focus={part === 0 && spot === ai}><Icon name={a === "again" ? "restore" : on ? "check" : "plus"} /><em>{a === "again" ? "Start over" : on ? "On My List" : "My List"}</em></span>
            {:else}
              <span class="tv-btn" class:main={ai === 0} class:going={a === "film" && filmState === "downloading"} class:tv-focus={part === 0 && spot === ai}>
                {#if a === "get"}<Icon name="download" />Download
                {:else if a === "film"}
                  {#if filmState === "get"}<Icon name="download" />Download
                  {:else if filmState === "looking"}<i class="tv-spin"></i>Finding it…
                  {:else if filmState === "starting"}<i class="tv-spin"></i>Starting…
                  {:else if filmState === "downloading"}<i class="tv-fill" style:width="{Math.max(3, filmDl.progress * 100)}%"></i><b>Downloading<small>{dlLine(filmDl)}</small></b>
                  {:else if filmState === "done"}<Icon name="check" />Downloaded
                  {:else}Not out yet{/if}
                {:else if a === "season"}<Icon name="download" />{seasonGet.label}{#if seasonGet.size}<small>{bytes(seasonGet.size)}</small>{/if}
                {:else if a === "quality"}<!-- drawn round, below -->{qualityName(page.kind === "movie" && filmPick ? filmPick.d.res : quality)}{#if page.kind === "movie" && filmPick?.r.size}<small>{bytes(filmPick.r.size)}</small>{/if}
                {:else if a === "play"}<Icon name="play" />{[next?.p?.resumeAt ? "Resume" : "Play", page.kind === "tv" && next?.it ? label(next.it) : ""].filter(Boolean).join(" ")}{#if next?.p?.resumeAt}<i class="tv-btn-bar"><i style:width="{pct(next.p)}%"></i></i>{/if}{/if}
              </span>
            {/if}
          {/each}
          {#if notice}<span class="tv-left warn">{notice}</span>{/if}
        </div>
      </div>
    </section>
    {#if epCards.length || similar.length}
      <main class="tv-lower" class:no-eps={!epCards.length} class:peek={part === 0} class:eps={part === 1 || part === 2}>
        {#if epCards.length}
          <div class="tv-seasons">
            {#if parts[1]}
              {#each seasonList as sn, si (sn)}<span class="tv-pill" class:on={sn === season} class:tv-focus={part === 1 && spot === si}>{sn ? `Season ${sn}` : "Specials"}</span>{/each}
            {:else}<span class="tv-pill on">{season ? `Season ${season}` : "Episodes"}</span>{/if}
          </div>
          <div class="tv-rail" class:on={part === 2}>
            <div class="tv-rail-strip" style:transform="translate3d(calc({-railAt} * var(--ep-step)), 0, 0)">
              {#each epCards as c, ei (c.key)}
                {#if ei >= railAt - 2 && ei <= railAt + 5}
                  {@const p = c.it ? progOf(c.it.path) : null}
                  {@const img = c.tm?.still || (c.it ? thumbURL(c.it.path, c.it.mtime) : "")}
                  {@const note = c.none ? ["", ""] : epNote(c)}
                  {@const firstOf = parts[1] && ei > 0 && epCards[ei - 1].s !== c.s}
                  <div class="tv-ep" data-key={c.key} class:tv-focus={part === 2 && spot === ei} class:soon={c.future || c.none} class:here={!!c.it} style:left="calc({ei} * var(--ep-step))">
                    <div class="tv-ep-img" style:background-image={img ? `url("${img}")` : "none"}>
                      {#if c.none}<span class="tv-ep-none">{c.waiting ? "Finding episodes…" : `Season ${c.s} isn't out yet`}</span>{/if}
                      {#if p}<div class="tv-bar"><i style:width="{p.watched ? 100 : pct(p)}%"></i></div>{/if}
                      {#if c.dl}<div class="tv-bar dl"><i style:width="{Math.max(3, c.dl.progress * 100)}%"></i></div>{/if}
                      {#if note[1] === "get"}<span class="tv-ep-glyph"><Icon name="download" /></span>
                      {:else if c.it && part === 2 && spot === ei}<span class="tv-ep-glyph play"><Icon name="play" /></span>{/if}
                    </div>
                    {#if !c.none}
                      <p class="tv-ep-top"><span>{firstOf ? `Season ${c.s} · ` : ""}{c.n != null ? `Episode ${c.n}` : "Extra"}</span>{#if note[0]}<em class={note[1]}>{note[0]}</em>{/if}</p>
                      <p class="tv-ep-name">{c.tm?.name || (c.it && c.n == null ? c.it.name : `Episode ${c.n}`)}</p>
                      {#if c.tm?.overview && part === 2 && spot === ei}<p class="tv-ep-about">{c.tm.overview}</p>{/if}
                    {/if}
                  </div>
                {/if}
              {/each}
            </div>
          </div>
        {/if}
        {#if similar.length}
          <h2 class="tv-lower-name tv-more">More like this</h2>
          <div class="tv-cards" class:dim={part !== 3} bind:this={simEl}>
            {#each similar as t, si (t.key)}
              {@const x = t.ext || infos[t.key]}
              <div class="tv-card" class:tv-focus={part === 3 && spot === si}>
                <div class="tv-img tv-sheen" style:background-image={x?.backdrop ? `url("${x.backdrop.replace("/w1280/", "/w300/")}")` : x?.poster ? `url("${x.poster}")` : "none"}></div>
                <p class="tv-name">{x?.title || t.title}</p>
              </div>
            {/each}
          </div>
        {/if}
      </main>
    {/if}
    </div>
  {/if}
  {#if queueing}<TvQueue bind:this={queuer} onClose={() => (queueing = false)} />{/if}
  {#if getting}<TvGet bind:this={getter} item={getting} versions={getting.versions} label={getting.label} anime={!!more?.anime} onClose={() => (getting = null)} onStarted={() => { if (getting?.key) taken[getting.key] = "started"; else if (getting?.kind === "movie" && page?.kind === "movie") taken.film = "started"; checkDownloads(); }} />{/if}
</div>

<style>
  /* Sizes and the look of where the remote is: tv.css. Big pictures are drawn on layers of their own, once: a tile
     changing redraws only the tile. */
  .tv-app { position: fixed; inset: 0; overflow: hidden; color: #fff; font-family: var(--sans); background: #000;
    --row-h: 34vh; --tile-w: 17.2vw; --tile-step: 18.6vw; --text-bottom: 46vh; }
  .tv-btn small { margin-left: .7vw; font-size: .82em; font-weight: 600; opacity: .62; }
  .tv-spin { display: inline-block; width: 1em; height: 1em; margin-right: .6vw; border-radius: 50%; border: .2em solid currentColor; border-right-color: transparent; vertical-align: -.15em; animation: tv-spin .8s linear infinite; }
  @keyframes tv-spin { to { transform: rotate(360deg); } }
  .tv-left.warn { color: #ff8a80; }
  /* Search: the keyboard on the left, under what's typed; posters on the right; the picture of the one in focus behind. */
  .ts { position: absolute; inset: 0; background: #000; }
  .ts-bg { position: absolute; inset: 0; background: center 20% / cover no-repeat; opacity: .32; }
  .ts-shade { position: absolute; inset: 0; background: linear-gradient(90deg, #000 0%, rgba(0, 0, 0, .85) 34%, rgba(0, 0, 0, .45) 100%), linear-gradient(0deg, #000, rgba(0, 0, 0, 0) 40%); }
  .ts-left { position: absolute; left: var(--tv-x); top: calc(var(--bar) + 5vh); width: 25.4vw; }
  .ts-query { margin: 0 0 3vh; height: 5vh; font-size: 2.3vw; font-weight: 700; letter-spacing: -.03em; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; display: flex; align-items: center; }
  .ts-query.ts-ph { color: rgba(255, 255, 255, .35); }
  .ts-caret { width: .18vw; height: 4.4vh; margin-left: .25vw; background: #0a84ff; border-radius: 1px; animation: ts-blink 1.1s steps(1) infinite; }
  @keyframes ts-blink { 50% { opacity: 0; } }
  .ts-keys { display: grid; grid-template-columns: repeat(6, 1fr); gap: .5vw; }
  .ts-key { display: grid; place-items: center; aspect-ratio: 1; border-radius: .6vw; font-size: 1.35vw; font-weight: 600; text-transform: uppercase; color: rgba(255, 255, 255, .78);
    background: rgba(255, 255, 255, .07); transition: transform var(--tv-quick) var(--tv-ease), background .15s, color .15s, box-shadow var(--tv-quick); }
  .ts-key.wide { grid-column: span 2; aspect-ratio: auto; height: 100%; min-height: 3.6vw; font-size: var(--tv-small); text-transform: none; }
  .active .ts-key.tv-focus { background: #fff; color: #000; transform: scale(1.14); box-shadow: var(--tv-lift); position: relative; z-index: 1; }
  .ts-right { position: absolute; left: 34.4vw; right: 0; top: calc(var(--bar) + 4.4vh); bottom: 0; overflow: hidden; }
  .ts-head { margin: 0 0 2.4vh; font-size: var(--tv-h2); font-weight: 700; letter-spacing: -.01em; }
  .ts-grid { display: grid; grid-template-columns: repeat(5, 10.6vw); column-gap: 1.6vw; row-gap: 3.4vh; transition: transform .36s var(--tv-ease); }
  .ts-grid .ts-card { position: relative; top: auto; width: 10.6vw; }
  .ts-own { position: absolute; left: .6vw; bottom: .8vh; z-index: 3; font-style: normal; font-size: .8vw; font-weight: 700; padding: .4vh .6vw; border-radius: 99vw; background: rgba(0, 0, 0, .62); color: #fff; }
  /* A title page. The picture stays put and darkens as the page slides up over it. */
  .tv-backdrop { position: absolute; inset: 0; z-index: 0; background: #000 center 20% / cover no-repeat; }
  .tv-page { z-index: 1; }
  /* What slides up past the menu goes dark under it. */
  .tv-topfade { position: absolute; z-index: 2; left: 0; right: 0; top: 0; height: 21vh; pointer-events: none; opacity: 0; transition: opacity .35s;
    background: linear-gradient(#000 0, #000 11vh, rgba(0, 0, 0, 0)); }
  .tv-topfade.on { opacity: 1; }
  .tv-backdrop::after { content: ""; position: absolute; inset: 0; background:
    linear-gradient(rgba(0, 0, 0, .28), rgba(0, 0, 0, 0) 16%),
    linear-gradient(90deg, rgba(0, 0, 0, .86) 0%, rgba(0, 0, 0, .5) 36%, rgba(0, 0, 0, 0) 64%),
    linear-gradient(0deg, rgba(0, 0, 0, .96) 0%, rgba(0, 0, 0, .7) 28%, rgba(0, 0, 0, 0) 56%); }
  .tv-backdrop i { position: absolute; inset: 0; z-index: 1; background: rgba(0, 0, 0, .74); opacity: 0; transition: opacity .45s var(--tv-ease); }
  .tv-backdrop i.on { opacity: 1; }
  .tv-title { position: absolute; inset: 0; --text-bottom: 19vh; }
  .tv-title .tv-hero-text { max-width: 40vw; }
  .tv-title .tv-about { -webkit-line-clamp: 2; color: rgba(255, 255, 255, .78); }
  /* Opened, a title shows only its picture, name and buttons; a strip of what's under them peeks at the bottom. */
  .tv-lower.peek .tv-seasons, .tv-lower.peek .tv-ep-top, .tv-lower.peek .tv-ep-name, .tv-lower.peek .tv-lower-name { opacity: 0; }
  .tv-lower.peek .tv-rail, .tv-lower.peek .tv-cards { opacity: .55; }
  .tv-lower.eps .tv-more, .tv-lower.eps .tv-cards { opacity: 0; }
  .tv-seasons, .tv-ep-top, .tv-ep-name, .tv-lower-name, .tv-rail, .tv-lower .tv-cards { transition: opacity .3s var(--tv-ease); }
  .tv-btn-bar { position: absolute; left: 1.6vw; right: 1.6vw; bottom: .9vh; height: .4vh; border-radius: 1vh; background: rgba(0, 0, 0, .18); overflow: hidden; }
  .tv-btn-bar i { display: block; height: 100%; background: currentColor; }
  .tv-btn.main { position: relative; }
  .tv-btn.tv-round.q b { font-size: var(--tv-label); font-weight: 800; letter-spacing: .04em; }
  .tv-title.solo { --text-bottom: 14vh; }
  .tv-title .tv-hero-text { transition: opacity .35s var(--tv-ease); }
  .tv-title.away .tv-hero-text { opacity: 0; }
  .tv-logo { display: block; width: 30vw; height: 15vh; object-fit: contain; object-position: left bottom; margin: 0 0 1.2vh; filter: drop-shadow(0 .4vh 1.6vh rgba(0, 0, 0, .55)); }
  h1.gone { position: absolute; width: 1px; height: 1px; overflow: hidden; clip-path: inset(50%); }
  h1.wait { visibility: hidden; }
  /* Buttons: the first is the wide one; My List and Start over are round, their name showing under them on the remote. */
  .tv-btn :global(svg) { width: 1.45vw; height: 1.45vw; stroke-width: 2.4; margin-right: .6vw; flex: none; }
  .tv-btn.main { min-width: 14vw; justify-content: center; }
  .tv-btn.tv-round { position: relative; width: 6.6vh; padding: 0; justify-content: center; }
  .tv-btn.tv-round :global(svg) { margin: 0; width: 1.6vw; height: 1.6vw; }
  .tv-btn.tv-round em { position: absolute; top: calc(100% + 1.3vh); left: 50%; transform: translateX(-50%); font-style: normal; font-size: var(--tv-label); font-weight: 700;
    color: #fff; white-space: nowrap; opacity: 0; transition: opacity .15s; }
  .active .tv-btn.tv-round.tv-focus em { opacity: 1; }
  .tv-btn.going { position: relative; overflow: hidden; min-width: 24vw; justify-content: flex-start; }
  .tv-btn.going b { position: relative; font-weight: 650; }
  .tv-fill { position: absolute; left: 0; top: 0; bottom: 0; background: rgba(126, 226, 160, .42); transition: width .6s var(--tv-ease); }
  .active .tv-btn.going.tv-focus { background: rgba(255, 255, 255, .26); color: #fff; box-shadow: var(--tv-ring), var(--tv-lift); }
  /* Episodes: one line through every season, the one the remote is on at its start. */
  .tv-lower { --ep-w: 22vw; --ep-step: 23.4vw; }
  .tv-lower.no-eps { top: 87vh; }
  .tv-rail { position: relative; height: calc(var(--ep-w) * 9 / 16 + 15vh); }
  .tv-rail-strip { position: absolute; left: var(--tv-x); top: 0; bottom: 0; width: 1px; transition: transform .34s var(--tv-ease); will-change: transform; }
  .tv-ep { position: absolute; top: 1.4vh; width: var(--ep-w); transition: opacity .25s; }
  .tv-rail.on .tv-ep:not(.tv-focus) { opacity: .62; }
  .tv-ep-img { position: relative; aspect-ratio: 16 / 9; border-radius: .9vw; background: #1c1c1e center / cover no-repeat; overflow: hidden;
    transition: transform var(--tv-quick) var(--tv-ease), box-shadow var(--tv-quick); transform-origin: center bottom; }
  .active .tv-ep.tv-focus .tv-ep-img { transform: scale(1.05); box-shadow: var(--tv-ring), var(--tv-lift); }
  .tv-ep.soon .tv-ep-img { filter: brightness(.5) saturate(.5); }
  .tv-ep-none { position: absolute; inset: 0; display: grid; place-items: center; padding: 1vw; text-align: center; font-size: var(--tv-body); font-weight: 650; color: #fff; }
  .tv-ep-glyph { position: absolute; right: .8vw; bottom: 1.3vh; width: 2.5vw; height: 2.5vw; border-radius: 50%; display: grid; place-items: center;
    background: rgba(0, 0, 0, .6); color: #fff; }
  .tv-ep-glyph.play { background: rgba(255, 255, 255, .92); color: #000; }
  .tv-ep-glyph :global(svg) { width: 1.25vw; height: 1.25vw; stroke-width: 2.4; }
  .tv-ep-top { display: flex; justify-content: space-between; align-items: baseline; gap: .8vw; margin: 2.2vh 0 0; font-size: var(--tv-label); font-weight: 750;
    letter-spacing: .08em; text-transform: uppercase; color: rgba(255, 255, 255, .58); white-space: nowrap; }
  .tv-ep-top em { font-style: normal; letter-spacing: .02em; text-transform: none; color: rgba(255, 255, 255, .8); }
  .tv-ep-top em.get { color: #fff; }
  .tv-ep-top em.going { color: #7ee2a0; }
  .tv-ep-top em.soon { color: rgba(255, 255, 255, .5); }
  .tv-ep-name { margin: .6vh 0 0; font-size: var(--tv-body); font-weight: 700; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .tv-ep-about { margin: .6vh 0 0; font-size: var(--tv-small); line-height: 1.38; color: rgba(255, 255, 255, .6);
    display: -webkit-box; -webkit-line-clamp: 2; -webkit-box-orient: vertical; overflow: hidden; }
  .tv-dl { position: absolute; top: .8vh; right: .8vw; font-style: normal; font-size: var(--tv-label); font-weight: 800; padding: .3vh .6vw; border-radius: 999px; background: rgba(0, 0, 0, .6); }
  .tv-bar.dl i { background: #7ee2a0; }
  .tv-hero { position: absolute; inset: 0; overflow: hidden; background: #000; contain: strict; will-change: transform; }
  .tv-hero-img { position: absolute; inset: 0; background: #000 center 20% / cover no-repeat; }
  /* The artwork fades into black under the menu, behind the words and under the rows. */
  .tv-hero-shade { position: absolute; inset: 0; background:
    linear-gradient(rgba(0, 0, 0, .28), rgba(0, 0, 0, 0) 16%),
    linear-gradient(90deg, rgba(0, 0, 0, .88) 0%, rgba(0, 0, 0, .55) 34%, rgba(0, 0, 0, 0) 62%),
    linear-gradient(0deg, #000 0%, #000 30%, rgba(0, 0, 0, .7) 45%, rgba(0, 0, 0, 0) 68%); }
  .tv-hero-text { position: absolute; z-index: 1; left: var(--tv-x); bottom: var(--text-bottom); max-width: 44vw; }
  .tv-hero.solo { --text-bottom: 14vh; }
  /* The billboard's place among its titles: thin lines, the one shown filling as it waits to move on. */
  .tv-dots { position: absolute; z-index: 1; right: var(--tv-x); bottom: var(--text-bottom); display: flex; gap: .4vw; }
  .tv-dots i { position: relative; width: .9vw; height: .45vh; border-radius: 1vh; background: rgba(255, 255, 255, .3); overflow: hidden; transition: width .4s var(--tv-ease); }
  .tv-dots i.on { width: 2.6vw; background: rgba(255, 255, 255, .45); }
  .tv-dots b { position: absolute; inset: 0; background: #fff; transform-origin: left; animation: tv-fill 9s linear forwards; }
  @keyframes tv-fill { from { transform: scaleX(0); } to { transform: scaleX(1); } }
  /* The picture drifts, slowly, as a film still would on Apple TV. */
  .tv-hero .tv-hero-img { animation: tv-drift 26s ease-in-out infinite alternate; transform-origin: 70% 30%; }
  @keyframes tv-drift { from { transform: scale(1.02); } to { transform: scale(1.09) translate3d(-1vw, .6vh, 0); } }
  .tv-logo.home { width: 24vw; height: 11vh; margin-bottom: 1.6vh; }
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
  .tv-actions { display: flex; align-items: center; gap: 1.4vw; margin-top: 3vh; width: max-content; max-width: 92vw; }
  .tv-actions > * { flex: none; white-space: nowrap; }
  .tv-btn { display: inline-flex; align-items: center; height: 6.6vh; padding: 0 2.1vw; border-radius: 99vw; font-size: var(--tv-body); font-weight: 650;
    background: rgba(255, 255, 255, .18); color: #fff; backdrop-filter: blur(12px); transition: transform var(--tv-quick) var(--tv-ease), background .15s, color .15s, box-shadow var(--tv-quick); }
  .active .tv-btn.tv-focus { transform: scale(var(--tv-grow)); background: #fff; color: #000; box-shadow: var(--tv-lift); }
  /* A wide button grows less, so it never reaches the one beside it. */
  .active .tv-btn.main.tv-focus, .active .tv-btn.going.tv-focus { transform: scale(1.045); }
  .tv-left { font-size: var(--tv-small); color: rgba(255, 255, 255, .75); }
  /* The rows: the list glides up and down, each row along; the tile in focus grows, lifts and takes the ring. */
  .tv-rows { position: absolute; left: 0; right: 0; top: 60vh; bottom: 0; overflow: hidden; contain: strict; will-change: transform; }
  /* What runs off the bottom of the screen fades out rather than being cut. */
  .tv-rows::after { content: ""; position: absolute; left: 0; right: 0; bottom: 0; height: 4vh; pointer-events: none; z-index: 3;
    background: linear-gradient(rgba(0, 0, 0, 0), rgba(0, 0, 0, .9)); }
  /* A title page: the picture and words, then its seasons, episodes and titles like it under them; the whole page
     slides up to reach the last. */
  .tv-page { position: absolute; inset: 0; transition: transform .45s var(--tv-ease); will-change: transform; }
  .tv-lower { position: absolute; left: 0; right: 0; top: 87vh; }
  .tv-lower-name { margin: 2vh var(--tv-x) 0; font-size: var(--tv-h2); font-weight: 700; }
  .tv-cards.dim { opacity: .55; }
  .tv-cast { margin: 1.2vh 0 0; font-size: var(--tv-small); color: rgba(255, 255, 255, .6); }
  .tv-track { position: absolute; inset: 0; transition: transform .38s var(--tv-ease); will-change: transform; }
  .tv-row { position: absolute; left: 0; right: 0; height: var(--row-h); transition: opacity .3s; }
  .tv-strip { position: absolute; left: var(--tv-x); top: 3.4vw; bottom: 0; width: 1px; transition: transform .32s var(--tv-ease); will-change: transform; }
  .tv-row h2 { margin: 0 var(--tv-x); font-size: var(--tv-h2); font-weight: 700; letter-spacing: -.01em; color: rgba(255, 255, 255, .92); }
  .tv-cards { display: flex; gap: 1.2vw; padding: 1.6vh var(--tv-x) 3vh; overflow: hidden; scroll-padding: 0 var(--tv-x); }
  .tv-card { position: absolute; top: 0; width: var(--tile-w); transition: transform var(--tv-quick) var(--tv-ease); transform-origin: center; }
  .tv-cards .tv-card { position: relative; flex: none; }
  .tv-img { position: relative; aspect-ratio: 16 / 9; border-radius: .9vw; background: #1c1c1e center / cover no-repeat; overflow: hidden; display: flex; align-items: flex-end;
    transition: box-shadow var(--tv-quick); }
  .tv-img::after { content: ""; position: absolute; inset: 0; pointer-events: none; box-shadow: inset 0 0 0 1px rgba(255, 255, 255, .06); border-radius: inherit; }
  .tv-img:has(.tv-bar)::after { background: linear-gradient(0deg, rgba(0, 0, 0, .55), rgba(0, 0, 0, 0) 30%); }
  .tv-img.tall { aspect-ratio: 2 / 3; }
  .tv-noart { position: absolute; inset: 0; display: grid; place-items: center; padding: 1vw; text-align: center; font-size: var(--tv-small); font-weight: 700; color: rgba(255, 255, 255, .7); }
  .tv-queue-card { font-size: 1.5vw; font-weight: 700; display: flex; flex-direction: column; align-items: center; justify-content: center; gap: .4vw; }
  .tv-queue-card small { font-size: 1vw; font-weight: 400; color: rgba(255, 255, 255, .6); }
  /* A tile's name under it, quiet until the remote is on it. */
  .tv-name { margin: 1.7vh .2vw 0; font-size: var(--tv-small); font-weight: 600; color: rgba(255, 255, 255, .62); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; transition: color .2s, transform var(--tv-quick) var(--tv-ease); }
  .tv-sub { margin: .4vh .2vw 0; font-size: var(--tv-label); font-weight: 600; color: rgba(255, 255, 255, .45); }
  .active .tv-card.tv-focus .tv-name { color: #fff; transform: translate3d(0, .9vh, 0); }
  /* Top 10: big outlined numbers, the poster leaning on each. */
  .tv-rank { position: absolute; left: -.6vw; bottom: -1.2vh; z-index: 0; font-size: 15vw; font-weight: 800; line-height: .8; letter-spacing: -.08em;
    color: #000; -webkit-text-stroke: .16vw rgba(255, 255, 255, .5); font-variant-numeric: tabular-nums; }
  .k-top .tv-img { position: relative; z-index: 1; width: 10.4vw; margin-left: auto; }

  .tv-bar { position: absolute; z-index: 1; left: .9vw; right: .9vw; bottom: .8vh; height: .5vh; border-radius: 1vh; background: rgba(255, 255, 255, .3); overflow: hidden; }
  .tv-bar i { display: block; height: 100%; background: #fff; }

  .tv-card .tv-img { transition: transform var(--tv-quick) var(--tv-ease), box-shadow var(--tv-quick); }
  .active .tv-card.tv-focus { z-index: 1; }
  .active .tv-card.tv-focus .tv-img { transform: scale(var(--tv-grow)); box-shadow: var(--tv-ring), var(--tv-lift); }
  .tv-row:not(.active) { opacity: .72; }
  .tv-seasons { display: flex; gap: .7vw; margin: 0 calc(var(--tv-x) - 1.5vw) .4vh; }
  .tv-pill { padding: 1.1vh 1.5vw; border-radius: 99vw; font-size: var(--tv-small); font-weight: 650; color: rgba(255, 255, 255, .7); transition: background .15s, color .15s, transform var(--tv-quick) var(--tv-ease); }
  .tv-pill.on { color: #fff; background: rgba(255, 255, 255, .16); }
  .active .tv-pill.tv-focus { background: #fff; color: #000; transform: scale(var(--tv-grow)); }
  /* Genres: chips along the top of Films and Series (and a genre's Films/Series tabs), and Home's genre tiles. */
  .tv-chip { position: absolute; top: .4vw; height: 3.4vw; display: grid; place-items: center; padding: 0 .8vw; border-radius: 99vw; font-size: var(--tv-small); font-weight: 650;
    color: rgba(255, 255, 255, .75); background: rgba(255, 255, 255, .08); white-space: nowrap; transition: background .15s, color .15s, transform var(--tv-quick) var(--tv-ease); }
  .tv-chip.on { color: #fff; background: rgba(255, 255, 255, .24); }
  .active .tv-chip.tv-focus { background: #fff; color: #000; transform: scale(var(--tv-grow)); }
  .tv-genre { position: absolute; top: 0; aspect-ratio: 16 / 9; border-radius: .9vw; overflow: hidden; display: flex; align-items: flex-end; padding: 1vw;
    font-size: 1.5vw; font-weight: 800; letter-spacing: -.01em; box-shadow: inset 0 0 0 1px rgba(255, 255, 255, .1); transition: transform var(--tv-quick) var(--tv-ease), box-shadow var(--tv-quick); }
  .tv-genre::before { content: ""; position: absolute; inset: 0; background: linear-gradient(0deg, rgba(0, 0, 0, .5), transparent 70%); }
  .tv-genre span { position: relative; }
  .active .tv-genre.tv-focus { transform: scale(var(--tv-grow)); box-shadow: 0 0 0 .25vw #fff, var(--tv-lift); }
  .g0 { background: linear-gradient(135deg, #c0392b, #4a0e0e); } .g1 { background: linear-gradient(135deg, #d4a017, #6b3d06); }
  .g2 { background: linear-gradient(135deg, #8e44ad, #26103f); } .g3 { background: linear-gradient(135deg, #16a085, #0b322c); }
  .g4 { background: linear-gradient(135deg, #2c3e50, #0a0e13); } .g5 { background: linear-gradient(135deg, #e67e22, #5a2304); }
  .g6 { background: linear-gradient(135deg, #2e86de, #0c2448); } .g7 { background: linear-gradient(135deg, #c2185b, #3e0920); }
</style>
