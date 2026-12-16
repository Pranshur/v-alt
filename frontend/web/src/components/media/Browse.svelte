<script>
  // Torrent search across the sites the owner chose. V-alt ships with none.
  import { openTitle as openTitleAnywhere } from "../../helpers/media.svelte.js";
  import { tmdb, tmdbKey as tmdbKeyOf } from "../../helpers/logic.js";
  import Icon from "../common/Icon.svelte";
  import Empty from "../common/Empty.svelte";
  import { bytes, get, ui, when } from "../../helpers/state.svelte.js";
  import { navigate, openLayer, route } from "../../helpers/state.svelte.js";
  import { untrack } from "svelte";
  import { CAM, describe, groupReleases, lookUp, norm, summarise } from "../../helpers/logic.js";
  import { view } from "../../helpers/media.svelte.js";

  let allSources = $state(null);
  // Anime is searched on the anime sites, films and series on the others.
  const scope = $derived(view.filter === "anime" ? "anime" : "general");
  const sources = $derived.by(() => {
    if (!allSources) return null;
    const mine = allSources.filter((s) => s.use === scope || s.use === "both");
    return mine.length ? mine : allSources;
  });
  // Every visit starts fresh, except a link to a search (#/browse/sandsea), which searches for that title.
  let source = $state("all");
  let searched = $state([]);
  let tried = $state([]);
  let kind = $state("");
  // A link such as #/browse/sandsea searches for that.
  let query = $state(route.query || "");
  let results = $state(null);
  let error = $state(null);
  let loading = $state(false);
  let streaming = $state(false); // results are showing, and more sites are still answering
  let timer, run = 0;
  // The film database only dresses up what the search found (posters, details); it never adds titles of its own.
  let tmdbKey = $state("");
  const keyReady = tmdbKeyOf().then((k) => (tmdbKey = k || ""));
  get("api/sites").then((d) => {
    allSources = d.sites || [];
    if (source !== "all" && !allSources.some((s) => s.id === source)) source = "all";
    if (query.trim()) search();
  }).catch(() => (allSources = []));


  // A short title matches thousands of torrents and each site returns only its first hundred, so the film
  // database's films of exactly that name are searched too, with their year: "welcome" also searches "welcome 2007".
  async function extraSearches(q) {
    await keyReady;
    if (!tmdbKey || kind === "tv" || /\b(19|20)\d\d\b/.test(q)) return [];
    try {
      const d = await tmdb("search/movie", { query: q, include_adult: "false" }, { key: tmdbKey, signal: AbortSignal.timeout(2500) });
      const want = norm(q);
      return (d.results || []).filter((x) => x.release_date && (norm(x.title || "") === want || norm(x.original_title || "") === want))
        .slice(0, 3).map((x) => `${q} ${x.release_date.slice(0, 4)}`);
    } catch { return []; }
  }

  // Results arrive a site at a time, merged by torrent, so the first show while slow sites are still answering.
  let ranFor = $state(""); // what the results are for, while the box may already say something else
  async function search() {
    const q = query.trim();
    if (!q || !sources?.length) { results = null; return; }
    const mine = ++run;
    ranFor = q;
    loading = true;
    streaming = false;
    error = null;
    resF = "";
    srcF = "";
    try {
      const also = await extraSearches(q);
      if (mine !== run) return;
      const params = new URLSearchParams({ q, kind, stream: "1", scope });
      if (source !== "all") params.set("site", source);
      for (const a of also) params.append("also", a);
      const res = await get(`api/torrent-search?${params}`, { stream: true, timeout: 30_000 });
      const byTorrent = new Map();
      const take = (m) => {
        if (m.type === "start") {
          searched = m.sites.map((s) => ({ ...s, found: 0 }));
          results = null;
        } else if (m.type === "results") {
          for (const r of m.results || []) {
            const k = r.hash || r.link;
            const had = byTorrent.get(k);
            if (!had || r.seeders > had.seeders) byTorrent.set(k, r);
          }
          searched = searched.map((s) => (s.id === m.site ? { ...s, ...m.report } : s));
          if (byTorrent.size) {
            results = [...byTorrent.values()].sort((a, b) => b.seeders - a.seeders);
            loading = false;
            streaming = true;
          }
        } else if (m.type === "done") {
          searched = m.sites || searched;
          tried = m.tried || [];
          results = [...byTorrent.values()].sort((a, b) => b.seeders - a.seeders);
        }
      };
      const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
      let buf = "";
      for (;;) {
        const { value, done } = await reader.read();
        if (mine !== run) { reader.cancel().catch(() => {}); return; }
        if (done) break;
        buf += value;
        for (let i; (i = buf.indexOf("\n")) >= 0;) {
          const line = buf.slice(0, i);
          buf = buf.slice(i + 1);
          if (line.trim()) take(JSON.parse(line));
        }
      }
      if (results === null) results = [];
    } catch (err) {
      if (mine === run) { error = err.message; results = null; }
    }
    if (mine === run) { loading = false; streaming = false; }
  }

  const typed = () => {
    clearTimeout(timer);
    if (query.trim().length >= 3) timer = setTimeout(search, 900);
  };
  const pick = (id) => { source = id; search(); };
  const pickKind = (k) => { kind = k; search(); };

  // Narrow by resolution and source without searching again. The sort orders the versions on a title's page,
  // and is remembered.
  let resF = $state("");
  let srcF = $state("");
  const SORTS = [["seeders", "Most shared"], ["quality", "Best quality"], ["small", "Smallest first"], ["large", "Largest first"], ["new", "Newest first"]];
  let sortBy = $state((() => { try { return localStorage.getItem("vault-torrent-sort") || "seeders"; } catch { return "seeders"; } })());
  const parsed = $derived((results || []).map((r) => ({ r, d: describe(r.title, r.via) })));
  function counted(key, rank) {
    const m = new Map();
    for (const { d } of parsed) { const e = m.get(d[key]) || { label: d[key], n: 0, rank: d[rank] }; e.n++; m.set(d[key], e); }
    return [...m.values()].sort((a, b) => (a.label === "Unknown") - (b.label === "Unknown") || b.rank - a.rank);
  }
  const resOptions = $derived(counted("res", "resRank"));
  const srcOptions = $derived(counted("src", "srcRank"));
  const ORDERS = {
    seeders: (a, b) => b.r.seeders - a.r.seeders,
    quality: (a, b) => b.d.resRank - a.d.resRank || b.d.srcRank - a.d.srcRank || b.r.seeders - a.r.seeders,
    small: (a, b) => (a.r.size || 0) - (b.r.size || 0),
    large: (a, b) => (b.r.size || 0) - (a.r.size || 0),
    new: (a, b) => (Date.parse(b.r.date) || 0) - (Date.parse(a.r.date) || 0),
  };
  const filtered = $derived(parsed.filter(({ d }) => (!resF || d.res === resF) && (!srcF || d.src === srcF)));
  const setSort = (id) => { sortBy = id; try { localStorage.setItem("vault-torrent-sort", id); } catch { /* this visit only */ } };

  // Releases become titles: one card per film or series, with its poster and details from the film database.
  // The busiest titles are looked up, four at a time; one the database doesn't know goes to "Other results".
  const LOOKUPS = 40;
  let infos = $state({}); // title key -> details, or null when the database doesn't know it
  let lookRun = 0;
  $effect(() => {
    const all = groupReleases(parsed).sort((a, b) => b.seeds - a.seeds).slice(0, LOOKUPS);
    const key = tmdbKey;
    const mine = ++lookRun;
    if (!key) return;
    const todo = untrack(() => all.filter((g) => !(g.key in infos)));
    let next = 0;
    const worker = async () => {
      while (next < todo.length && mine === lookRun) {
        const g = todo[next++];
        const info = await lookUp(g, key);
        if (mine === lookRun) infos[g.key] = info;
      }
    };
    for (let k = 0; k < 4; k++) worker();
  });
  // Whether a title is what was searched for: one of the searched words in its name. A site's release can carry a
  // name in its uploader's tag ("[Kaze Kun Hu] Ashfall 066") and still be another show.
  const words = $derived(norm(ranFor).split(" ").filter((w) => w.length >= 3 && !/^\d+$/.test(w)));
  const about = (info, g) => !words.length || words.some((w) => ` ${norm(info.title)} ${norm(g.title)} `.includes(` ${w}`));
  const display = $derived.by(() => {
    const busiest = new Set(groupReleases(parsed).sort((a, b) => b.seeds - a.seeds).slice(0, LOOKUPS).map((g) => g.key));
    const cards = new Map(), other = [];
    for (const g of groupReleases(filtered)) {
      const info = infos[g.key];
      if (info && !about(info, g)) other.push(g);
      else if (info) {
        // Two spellings of one film ("Sun Fox" and "Sun-Fox") meet here, under its database entry.
        const c = cards.get(info.id);
        if (c) c.versions.push(...g.versions);
        else cards.set(info.id, { ...g, versions: [...g.versions], info });
      } else if (!tmdbKey) {
        cards.set(g.key, { ...g, info: undefined });
      } else if (info === undefined && busiest.has(g.key)) {
        // Still being looked up: shown once it's known what it is, rather than as an empty poster.
      } else other.push(g);
    }
    // Anime mode: only what the film database calls anime.
    if (view.filter === "anime") return {
      cards: [...cards.values()].filter((c) => c.info?.anime).map((c) => ({ ...summarise(c), info: c.info })).sort((a, b) => b.seeds - a.seeds),
      other: [],
    };
    return {
      cards: [...cards.values()].map((c) => ({ ...summarise(c), info: c.info })).sort((a, b) => b.seeds - a.seeds),
      other: other.flatMap((g) => g.versions.map((v) => ({ ...v, g }))).toSorted((a, b) => b.d.everywhere - a.d.everywhere || ORDERS[sortBy](a, b)),
    };
  });
  // A title opens on its page, like anywhere else in Media; Get there shows the downloads this search found.
  // One already on the NAS opens its own page instead, ready to play.
  const openTitle = (g, info) => openTitleAnywhere(info ? { ...info, posterLarge: info.poster ? info.poster.replace("/w342/", "/w780/") : "" } : { title: g.title, kind: g.kind, year: g.year },
    { group: g, order: ORDERS[sortBy] });

  // Everything that narrows or orders the results lives in one panel, behind one button.
  let filtersOpen = $state(false);
  const active = $derived((source !== "all") + !!kind + !!resF + !!srcF);
  const failedSites = $derived(searched.filter((s) => s.error));
  function resetFilters() { resF = ""; srcF = ""; if (source !== "all" || kind) { source = "all"; kind = ""; search(); } }

</script>

{#snippet chips(label, options, value, choose)}
  <section class="fp-group">
    <h3>{label}</h3>
    <div class="fp-chips" role="tablist" aria-label={label}>
      {#each options as o (o.id)}
        <button role="tab" aria-selected={value === o.id} class:warn={o.warn} onclick={() => choose(o.id)}>{o.label}{#if o.n != null}<b>{o.n}</b>{/if}</button>
      {/each}
    </div>
  </section>
{/snippet}

<header class="top">
  <button class="square" aria-label="Back" onclick={() => navigate("#/library/discover")}><Icon name="back" /></button>
  <div class="top-title"><h1>Find</h1></div>
  <div class="glass-group">
    {#if ui.me?.role !== "member"}
      <button aria-label="Choose sites" onclick={() => navigate("#/mediasettings")}><Icon name="list" /></button>
    {/if}
  </div>
</header>

{#if sources && !sources.length}
  <div class="setup">
    <b>Choose which sites to search</b>
    <p>Pick the sites you want from the catalogue, by name. Every search then covers all of them at once.</p>
    <div class="dialog-actions"><button class="pill primary" onclick={() => navigate("#/mediasettings")}>Choose sites</button></div>
  </div>
{:else if sources}
  <div class="search-row">
    <div class="searchbar">
      <Icon name="search" />
      <input bind:value={query} oninput={typed} type="search" placeholder="Films and series" aria-label="Search torrents" autocomplete="off" enterkeyhint="search"
        onkeydown={(ev) => { if (ev.key === "Enter") { clearTimeout(timer); search(); } }} />
    </div>
    <button class="round filter-btn" class:on={active} aria-label="Filter and sort" onclick={() => (filtersOpen = true)}>
      <Icon name="sort" />{#if active}<i>{active}</i>{/if}
    </button>
  </div>

  {#if loading}
    <div class="loading"><div class="spinner" role="status" aria-label="Loading"></div><p class="readout searching">Searching {source === "all" ? `${sources.length} ${sources.length === 1 ? "site" : "sites"}` : sources.find((x) => x.id === source)?.name}…</p></div>
  {:else if error}
    <Empty glyph="info" title="The search didn't work" text={error} />
  {:else if results && !results.length}
    <Empty glyph="search" title="Nothing found" text={failedSites.length ? `${failedSites.map((s) => `${s.name} ${s.error}`).join(". ")}.` : "Try fewer words, or another kind."} />
  {:else if results}
    <p class="result-count">
      {#if view.filter === "anime"}<span class="anime-only">Anime only</span> · {/if}{display.cards.length} {display.cards.length === 1 ? "title" : "titles"} · {filtered.length} {filtered.length === 1 ? "release" : "releases"}{#if streaming} · <span class="still-searching">still searching…</span>{/if}
      {#if failedSites.length}<span class="site-fail">{failedSites.map((s) => `${s.name} ${s.error}`).join(". ")}.</span>{/if}
    </p>
    {#if !display.cards.length && !display.other.length}<Empty glyph="search" title="Nothing matches" text="Loosen the filters to see more." />{/if}
    <div class="posters titles">
      {#each display.cards as c (c.info?.id || c.key)}
        <button class="poster title-card" onclick={() => openTitle(c, c.info)}>
          <span class="poster-img">
            {#if c.info?.poster}<img src={c.info.poster} alt="" loading="lazy" />
            {:else}<span class="poster-blank" class:loading={c.info === undefined && tmdbKey}>{c.info === undefined && tmdbKey ? "" : c.title}</span>{/if}
            {#if c.best}<i class="res">{c.best}</i>{/if}
            {#if !c.easy}<span class="vlc-cone" title="Plays in VLC" aria-label="Plays in VLC"><Icon name="cone" /></span>{/if}
          </span>
          <span class="poster-title">{c.info?.title || c.title}</span>
          <span class="poster-meta">{[c.info?.year || c.year, c.kind === "tv" ? "Series" : "", `${c.count} ${c.count === 1 ? "version" : "versions"}`].filter(Boolean).join(" · ")}</span>
        </button>
      {/each}
    </div>
    {#if display.other.length}
      <h2 class="other-head">Other results</h2>
      <div class="hits">
        {#each display.other as { r, d, g }, i (r.link + i)}
          <button class="hit torrent" onclick={() => openTitle(g, null)}>
            <span class="hit-main">
              <span class="hit-title">{d.title}{#if d.year}<small>{d.year}</small>{/if}{#if d.ep}<small>{d.ep}</small>{/if}</span>
              <span class="hit-meta">
                {#if d.res !== "Unknown"}<i class="res">{d.res}</i>{/if}
                {#if !d.everywhere}<span class="vlc-cone inline" title="Plays in VLC" aria-label="Plays in VLC"><Icon name="cone" /></span>{/if}
                <span class:lvl-warning={CAM.includes(d.src)}>{d.src !== "Unknown" ? d.src : "Unknown source"}</span> · {bytes(r.size || 0)} · {r.via}
              </span>
            </span>
            <span class="hit-seeds" class:low={r.seeders < 5} aria-label="{r.seeders} sharing"><Icon name="upload" />{r.seeders}</span>
          </button>
        {/each}
      </div>
    {/if}
  {:else}
    <Empty glyph="search" title="Find films and series" text="Every site at once, duplicates merged. Pick a version, and it goes into Movies or TV Shows by itself." />
  {/if}

  {#if filtersOpen}
    <div class="scrim" role="presentation" onclick={(ev) => { if (ev.target === ev.currentTarget) filtersOpen = false; }} onkeydown={(ev) => { if (ev.key === "Escape") filtersOpen = false; }}>
      <div class="sheet filter-panel" role="dialog" aria-label="Filter and sort" tabindex="-1">
        <div class="fp-head">
          <button class="text-btn" onclick={resetFilters} disabled={!active}>Reset</button>
          <b>Filter</b>
          <button class="text-btn strong" onclick={() => (filtersOpen = false)}>Done</button>
        </div>
        <div class="fp-body">
          {@render chips("Sort versions by", SORTS.map(([id, label]) => ({ id, label })), sortBy, setSort)}
          {@render chips("Kind", [["", "Everything"], ["movie", "Movies"], ["tv", "TV"]].map(([id, label]) => ({ id, label })), kind, pickKind)}
          {@render chips("Sites", [{ id: "all", label: "All sites" }, ...sources.map((s) => {
            const st = searched.find((x) => x.id === s.id);
            return { id: s.id, label: s.name, n: st ? (st.error ? "✕" : st.found) : null, warn: !!st?.error };
          })], source, pick)}
          {#if results?.length}
            {@render chips("Resolution", [{ id: "", label: "Any" }, ...resOptions.map((o) => ({ id: o.label, label: o.label, n: o.n }))], resF, (v) => (resF = v))}
            {@render chips("Source", [{ id: "", label: "Any" }, ...srcOptions.map((o) => ({ id: o.label, label: o.label, n: o.n, warn: CAM.includes(o.label) }))], srcF, (v) => (srcF = v))}
          {/if}
          {#if tried.length > 1}<p class="readout fp-note">Also searched {tried.slice(1).map((t) => `“${t}”`).join(", ")}.</p>{/if}
        </div>
      </div>
    </div>
  {/if}
{:else}
  <div class="loading"><div class="spinner" role="status" aria-label="Loading"></div></div>
{/if}
