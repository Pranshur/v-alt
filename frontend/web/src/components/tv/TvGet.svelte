<script>
  // Getting a title from the TV, with the remote alone: over its page, the search runs, then the choices come as big
  // cards. A film: its qualities (Full HD first, with what each costs and how fast it'll come); OK takes the best of
  // the one in focus, and Down lists that quality's downloads to pick one by hand. A series: its seasons along the top,
  // then the whole season (when there's a download of it) and each episode; OK takes the best of each, and the panel
  // stays open for more. Only ever opened from a title someone searched for.
  import { onMount } from "svelte";
  import { fade, fly } from "svelte/transition";
  import { cubicOut } from "svelte/easing";
  import { post } from "../../helpers/state.svelte.js";
  import { findTitle } from "../../helpers/media.svelte.js";
  import { seasonDetails } from "../../helpers/media.svelte.js";
  import { RES_NOTE, bestOf, health, qualitiesOf, resName, sizeSpan, suggestedQuality } from "../../helpers/logic.js";
  import { bytes } from "../../helpers/logic.js";

  // versions, when given, are one episode's or one season's downloads, found already by the series page: they're shown
  // as a film's are (qualities, then Down for each download), under label ("Season 2 · Episode 4").
  let { item, anime = false, versions: given = null, label = "", onClose = () => {}, onStarted = () => {} } = $props();
  const series = $derived(item.kind === "tv" && !given);

  let state = $state("finding"); // finding, none, failed, choose, done
  let group = $state(null);
  let more = $state(true); // some sites still to answer: the choices may grow
  // The choices come as the first sites answer, and fill in as the rest do.
  const found = (g) => {
    if (!g) return;
    group = g;
    if (state === "finding") { state = "choose"; start(); }
  };
  onMount(() => {
    if (given) { more = false; found({ versions: given }); return; }
    findTitle(item, anime, found)
      .then((g) => { found(g); more = false; if (!group) state = "none"; })
      .catch(() => { more = false; if (!group) state = "failed"; });
  });

  // ---- A film: qualities, then (Down) that quality's downloads ----
  const quals = $derived(group && !series ? qualitiesOf(group.versions) : []);
  // ---- A series: seasons, then the whole season and its episodes ----
  const bySeason = $derived.by(() => {
    const m = new Map();
    if (group && series) for (const v of group.versions) {
      const k = v.d.season ?? -1;
      if (!m.has(k)) m.set(k, []);
      m.get(k).push(v);
    }
    return m;
  });
  const seasons = $derived([...bySeason.keys()].sort((a, b) => (a <= 0) - (b <= 0) || (a === -1) - (b === -1) || a - b));
  let season = $state(null);
  const inSeason = $derived(bySeason.get(season) || []);
  let focusKey = null;
  $effect(() => {
    if (!series || part !== 1 || !focusKey) return;
    const i = choices.findIndex((c) => c.key === focusKey);
    if (i >= 0 && i !== spot) spot = i;
  });
  const choices = $derived.by(() => {
    if (!series) return [];
    const packs = inSeason.filter((v) => v.d.episode == null);
    const eps = new Map();
    for (const v of inSeason) if (v.d.episode != null) eps.set(v.d.episode, [...(eps.get(v.d.episode) || []), v]);
    return [
      ...(packs.length ? [{ key: "all", label: season > 0 ? `Season ${season}` : "All of it", sub: "Every episode", best: bestOf(packs) }] : []),
      ...[...eps].sort((a, b) => a[0] - b[0]).map(([n, list]) => ({ key: `e${n}`, n, label: `Episode ${n}`, best: bestOf(list) })),
    ];
  });
  let names = $state(null);
  $effect(() => {
    const s = season;
    names = null;
    if (series && s > 0) seasonDetails(item, s).then((m) => { if (season === s) names = m; }).catch(() => {});
  });

  // Where the remote is: part 0 the qualities (or seasons), part 1 the downloads (or the season's choices).
  let part = $state(0), spot = $state(0), sub = $state(0);
  function start() {
    if (series) {
      season = seasons.findLast((k) => k > 0) ?? seasons[0];
      part = 1; spot = 0;
    } else {
      spot = Math.max(0, quals.findIndex((q) => q.res === suggestedQuality(quals)));
      focusRes = quals[spot]?.res;
    }
  }
  let focusRes = null; // the quality in focus, kept while more arrive and the cards shift
  $effect(() => {
    if (series || part !== 0 || !focusRes) return;
    const i = quals.findIndex((q) => q.res === focusRes);
    if (i >= 0 && i !== spot) spot = i;
  });
  const versions = $derived(!series && quals[spot] ? quals[spot].list.slice(0, 6) : []);

  // Taking a download: once per link; a film's panel then says it's on its way.
  let taken = $state({}); // link -> "new" or "already"
  let sending = $state("");
  async function take(v) {
    if (!v || sending || taken[v.r.link]) return;
    sending = v.r.link;
    try {
      const res = await post("api/torrent-search/get", { link: v.r.link, kind: item.kind });
      taken[v.r.link] = res.duplicate ? "already" : "new";
      onStarted();
      if (!series) state = "done";
    } catch (err) {
      problem = err.message || "That didn't start. Try another.";
      setTimeout(() => (problem = ""), 4000);
    }
    sending = "";
  }
  let problem = $state("");

  export function key(k) {
    if (state !== "choose") { if (k === "Enter" || k === " ") onClose(); return; }
    if (series) {
      if (k === "ArrowUp") { if (part === 1 && seasons.length > 1) { part = 0; spot = seasons.indexOf(season); } }
      else if (k === "ArrowDown") { if (part === 0) { part = 1; spot = 0; } }
      else if (k === "ArrowLeft" || k === "ArrowRight") {
        const n = part === 0 ? seasons.length : choices.length;
        spot = Math.max(0, Math.min(n - 1, spot + (k === "ArrowLeft" ? -1 : 1)));
        if (part === 0) { season = seasons[spot]; focusKey = null; } else focusKey = choices[spot]?.key;
      } else if ((k === "Enter" || k === " ") && part === 1) take(choices[spot]?.best);
      return;
    }
    if (part === 0) {
      if (k === "ArrowLeft" || k === "ArrowRight") { spot = Math.max(0, Math.min(quals.length - 1, spot + (k === "ArrowLeft" ? -1 : 1))); focusRes = quals[spot]?.res; }
      else if (k === "ArrowDown") { if (versions.length) { part = 1; sub = 0; } }
      else if (k === "Enter" || k === " ") take(quals[spot]?.list[0]);
    } else {
      if (k === "ArrowDown") sub = Math.min(versions.length - 1, sub + 1);
      else if (k === "ArrowUp") { if (sub === 0) part = 0; else sub--; }
      else if (k === "Enter" || k === " ") take(versions[sub]);
    }
  }
  const seasonName = (k) => (k === -1 ? "Other" : k === 0 ? "Specials" : `Season ${k}`);
  const speed = (v) => health(v?.r.seeders || 0);
</script>

<div class="tg" role="dialog" aria-modal="true" aria-label="Get {item.title}" transition:fade={{ duration: 220 }}>
  <div class="tg-art" style:background-image={item.backdrop ? `url("${item.backdrop}")` : "none"}></div>
  <div class="tg-shade"></div>
  <div class="tg-body" in:fly={{ y: 30, duration: 420, easing: cubicOut }}>
    <p class="tg-kicker">Get{#if label} · {label}{/if}</p>
    <h1>{item.title}</h1>

    {#if state === "finding"}
      <div class="tg-finding"><span class="tg-pulse"></span><p>Looking everywhere for {item.title}…</p></div>
    {:else if state === "none" || state === "failed"}
      <p class="tg-say">{state === "none" ? "No downloads for it yet. It's on My List if you added it; look again in a few days." : "The search didn't work. Try again in a moment."}</p>
      <span class="tv-btn tv-focus tg-ok">OK</span>
    {:else if state === "done"}
      {@const was = Object.values(taken)[0]}
      <div class="tg-done" in:fly={{ y: 20, duration: 380, easing: cubicOut }}>
        <span class="tg-tick">✓</span>
        <div>
          <p class="tg-big">{was === "already" ? "Already on its way" : "On its way"}</p>
          <p class="tg-say">It'll be under Films &amp; Series when it's done. You'll see it coming on Home.</p>
        </div>
      </div>
      <span class="tv-btn tv-focus tg-ok">Done</span>
    {:else if !series}
      <p class="tg-say">{quals.length > 1 ? "Pick a quality. OK takes the best one; Down to choose." : "OK takes the best one; Down to choose."}</p>
      <div class="tg-quals">
        {#each quals as q, qi (q.res)}
          {@const [lvl, fast] = speed(q.list[0])}
          <div class="tg-qual" class:tv-focus={part === 0 && spot === qi} class:chosen={part === 1 && spot === qi}>
            <b>{resName(q.res)}</b>
            <span class="tg-note">{RES_NOTE[q.res]}</span>
            <span class="tg-facts">{sizeSpan(q) || "Size not stated"}</span>
            <span class="tg-tags"><i class="lvl-{lvl}">{fast}</i>{#if q.easy}<i class="lvl-good">Plays everywhere</i>{/if}</span>
            {#if sending && q.list[0]?.r.link === sending}<span class="tg-sending">Starting…</span>{/if}
          </div>
        {/each}
      </div>
      {#if part === 1}
        <div class="tg-list" in:fly={{ y: 16, duration: 260 }}>
          {#each versions as v, vi (v.r.link)}
            {@const [lvl, fast] = speed(v)}
            <div class="tg-row" class:tv-focus={sub === vi}>
              <span class="tg-size">{v.r.size ? bytes(v.r.size) : "—"}</span>
              <span class="lvl-{lvl}">{fast}</span>
              {#if v.d.everywhere}<span class="lvl-good">Plays everywhere</span>{/if}
              <span class="tg-name">{v.r.title}</span>
            </div>
          {/each}
        </div>
      {/if}
    {:else}
      {#if seasons.length > 1}
        <div class="tg-seasons">
          {#each seasons as k, si (k)}<span class="tg-pill" class:on={k === season} class:tv-focus={part === 0 && spot === si}>{seasonName(k)}</span>{/each}
        </div>
      {/if}
      <p class="tg-say">OK takes the best download of each. Take as many as you like; Back when you're done.</p>
      <div class="tg-eps" style:transform="translate3d(calc({-Math.max(0, (part === 1 ? spot : 0) - 1)} * 22vw), 0, 0)">
        {#each choices as c, ci (c.key)}
          {@const got = c.best && taken[c.best.r.link]}
          <div class="tg-ep" class:all={c.key === "all"} class:tv-focus={part === 1 && spot === ci} class:got>
            <b>{c.label}</b>
            <span class="tg-note">{c.sub || names?.get(c.n)?.name || ""}</span>
            {#if c.best}<span class="tg-facts">{resName(c.best.d.res)} · {c.best.r.size ? bytes(c.best.r.size) : "size not stated"}</span>{/if}
            <span class="tg-state">{got ? "✓ Downloading" : sending === c.best?.r.link ? "Starting…" : ""}</span>
          </div>
        {/each}
      </div>
      {#if !choices.length}<p class="tg-say">Nothing for this season yet.</p>{/if}
    {/if}
    {#if state === "choose" && more}<p class="tg-more"><span class="tg-pulse small"></span>Still looking on a few sites…</p>{/if}
    {#if problem}<p class="tg-problem" transition:fade>{problem}</p>{/if}
  </div>
</div>

<style>
  .tg { position: fixed; inset: 0; z-index: 30; color: #fff; overflow: hidden; }
  .tg-art { position: absolute; inset: -4vh; background: #000 center / cover no-repeat; filter: blur(28px) saturate(1.25) brightness(.55); transform: scale(1.08); }
  .tg-shade { position: absolute; inset: 0; background: linear-gradient(180deg, rgba(0, 0, 0, .35), rgba(0, 0, 0, .82) 70%); }
  .tg-body { position: absolute; left: var(--tv-x); right: var(--tv-x); top: 14vh; }
  .tg-kicker { margin: 0; font-size: var(--tv-label); font-weight: 700; letter-spacing: .18em; text-transform: uppercase; color: rgba(255, 255, 255, .6); }
  h1 { margin: .6vh 0 1.6vh; font-size: var(--tv-display); font-weight: 800; letter-spacing: -.03em; line-height: 1.02; }
  .tg-say { margin: 0 0 3vh; font-size: var(--tv-body); color: rgba(255, 255, 255, .72); max-width: 60vw; }
  .tg-finding { display: flex; align-items: center; gap: 1.4vw; margin-top: 4vh; font-size: var(--tv-h2); color: rgba(255, 255, 255, .8); }
  .tg-pulse { width: 1.6vw; height: 1.6vw; border-radius: 50%; background: #fff; animation: tg-pulse 1.1s ease-in-out infinite; }
  @keyframes tg-pulse { 0%, 100% { transform: scale(.6); opacity: .35; } 50% { transform: scale(1); opacity: 1; } }
  .tg-more { display: flex; align-items: center; gap: .8vw; margin-top: 3vh; font-size: var(--tv-small); color: rgba(255, 255, 255, .6); }
  .tg-pulse.small { width: .9vw; height: .9vw; }
  .tg-quals { display: flex; gap: 1.6vw; }
  .tg-qual, .tg-ep { position: relative; display: flex; flex-direction: column; gap: .7vh; width: 20vw; padding: 2.6vh 1.6vw; border-radius: 1.2vw;
    background: rgba(255, 255, 255, .08); box-shadow: inset 0 0 0 1px rgba(255, 255, 255, .1);
    transition: transform var(--tv-quick) var(--tv-ease), background var(--tv-quick), box-shadow var(--tv-quick); }
  .tg-qual b, .tg-ep b { font-size: var(--tv-h1); font-weight: 800; letter-spacing: -.02em; }
  .tg-note { font-size: var(--tv-small); color: rgba(255, 255, 255, .7); min-height: 1.3em; }
  .tg-facts { font-size: var(--tv-body); font-weight: 600; }
  .tg-tags { display: flex; gap: .6vw; flex-wrap: wrap; margin-top: .6vh; }
  .tg-tags i, .tg-row span[class^="lvl-"] { font-style: normal; font-size: var(--tv-label); font-weight: 700; padding: .4vh .7vw; border-radius: 999px; background: rgba(255, 255, 255, .1); }
  .lvl-good { color: #7ee2a0; } .lvl-warning { color: #ffd27a; } .lvl-critical { color: #ff8a80; }
  .tg-qual.tv-focus, .tg-ep.tv-focus { background: #fff; color: #000; transform: scale(var(--tv-grow)) translateY(var(--tv-lift)); box-shadow: var(--tv-ring); }
  .tg-qual.tv-focus .tg-note, .tg-ep.tv-focus .tg-note { color: rgba(0, 0, 0, .6); }
  .tg-qual.tv-focus .tg-tags i { background: rgba(0, 0, 0, .08); }
  .tg-qual.tv-focus .lvl-good { color: #137a3a; } .tg-qual.tv-focus .lvl-warning { color: #8a5a00; } .tg-qual.tv-focus .lvl-critical { color: #b3261e; }
  .tg-qual.chosen { box-shadow: inset 0 0 0 2px #fff; }
  .tg-sending, .tg-state { font-size: var(--tv-small); font-weight: 700; }
  .tg-list { margin-top: 3vh; display: flex; flex-direction: column; gap: .8vh; max-width: 82vw; }
  .tg-row { display: flex; align-items: center; gap: 1.2vw; padding: 1.4vh 1.4vw; border-radius: .8vw; font-size: var(--tv-small); background: rgba(255, 255, 255, .05); }
  .tg-row.tv-focus { background: #fff; color: #000; box-shadow: var(--tv-ring); }
  .tg-row.tv-focus span[class^="lvl-"] { background: rgba(0, 0, 0, .08); }
  .tg-row.tv-focus .lvl-good { color: #137a3a; } .tg-row.tv-focus .lvl-warning { color: #8a5a00; } .tg-row.tv-focus .lvl-critical { color: #b3261e; }
  .tg-ep.tv-focus .tg-facts, .tg-ep.tv-focus b { color: #000; }
  .tg-size { font-weight: 700; min-width: 7vw; font-size: var(--tv-body); }
  .tg-name { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; opacity: .55; }
  .tg-seasons { display: flex; gap: .8vw; margin-bottom: 2.4vh; }
  .tg-pill { padding: 1.1vh 1.4vw; border-radius: 999px; font-size: var(--tv-body); font-weight: 650; color: rgba(255, 255, 255, .75); background: rgba(255, 255, 255, .08);
    transition: transform var(--tv-quick) var(--tv-ease), background var(--tv-quick); }
  .tg-pill.on { color: #fff; box-shadow: inset 0 0 0 2px rgba(255, 255, 255, .7); }
  .tg-pill.tv-focus { background: #fff; color: #000; transform: scale(var(--tv-grow)); box-shadow: var(--tv-ring); }
  .tg-eps { display: flex; gap: 2vw; transition: transform .35s var(--tv-ease); }
  .tg-ep { flex: none; }
  .tg-ep.all:not(.tv-focus) { background: rgba(255, 255, 255, .14); }
  .tg-ep.got:not(.tv-focus) { box-shadow: inset 0 0 0 2px #7ee2a0; }
  .tg-ep.got .tg-state { color: #7ee2a0; } .tg-ep.got.tv-focus .tg-state { color: #137a3a; }
  .tg-done { display: flex; align-items: center; gap: 2vw; margin: 3vh 0 4vh; }
  .tg-tick { display: grid; place-items: center; width: 6vw; height: 6vw; border-radius: 50%; background: #7ee2a0; color: #00361a; font-size: 3vw; font-weight: 800; }
  .tg-big { margin: 0 0 .8vh; font-size: var(--tv-h1); font-weight: 800; }
  .tg-done .tg-say { margin: 0; }
  .tg-ok { display: inline-block; }
  .tg-problem { margin-top: 3vh; font-size: var(--tv-body); color: #ff8a80; }
</style>
