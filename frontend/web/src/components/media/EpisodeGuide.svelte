<script>
  // A series' episodes, a season or arc at a time: every one, with its picture and story, marked Downloaded when
  // it's on the NAS (a tap plays it), or with what can be had of it (a tap gets it: on its own, or just it out of its
  // arc's or season's pack). Anime goes by arc, numbered straight through; any other series by season. Used on a
  // title's page and on a series' page in the library.
  import { untrack } from "svelte";
  import Icon from "../common/Icon.svelte";
  import { openLayer } from "../../helpers/state.svelte.js";
  import { get, toast } from "../../helpers/state.svelte.js";
  import { arcEpisodes, arcsOf, hours } from "../../helpers/media.svelte.js";
  import { arcEp, arcOfEp, ofTitle, placeOf } from "../../helpers/logic.js";
  import { RES_ORDER, describe, groupReleases, norm } from "../../helpers/logic.js";
  import { findReleases } from "../../helpers/media.svelte.js";

  // searching: whether to look for its downloads and offer Get (only for a title someone searched for).
  // have: the series' files on the NAS, when known; play and menu: what a tap on one, and its "…", do; detail: more
  // about one (its quality, size, subtitles); arcs and arcN can be followed from outside; el: where the list starts.
  let { item, group = null, have = null, play = null, menu = null, detail = null, airing = false, searching = true, arcs = $bindable(null), arcN = $bindable(0), el = $bindable(), nextLabel = $bindable("") } = $props();
  const info = $derived(item.id ? item : null);
  // Anime goes by arc, the way the film database files it (Tide Seekers: First Sea … Last Isle): the
  // arcs as chips, the one picked with its episodes right on the page (picture, name, what happens), each with its
  // own Get, and the whole arc at once. The newest arc is picked first.
  // svelte-ignore state_referenced_locally
  if (item.kind === "tv" && item.id) arcsOf(item).then((a) => { arcs = a; if (a) { arcN = a.at(-1).n; if (searching) findAll(); } });
  const arc = $derived(arcs?.find((a) => a.n === arcN));
  // Anime goes by arc, on the anime sites; any other series by season, on the sites for films and series.
  const anime = $derived(!!arcs?.anime);
  const scope = $derived(anime ? "anime" : "general");
  const unit = $derived(anime ? "arc" : "season");
  // How an episode is called: straight through for anime ("Ep 1114"), by season for the rest ("S2 E3").
  // A show with one season (a miniseries) numbers its episodes plainly: "Episode 3", not "S1 E3".
  const single = $derived(!!arcs && arcs.length === 1);
  const epLabel = (n) => (anime || !arc ? `Ep ${n}` : single ? `Episode ${n}` : `S${arc.n} E${n - arc.start + 1}`);
  // An episode's name; the film database's stand-in for one not named yet ("Episode 20", counted within its season)
  // is numbered the way this list numbers it.
  const nameOf = (n, e) => (!e?.name || /^episode \d+$/i.test(e.name.trim()) ? `Episode ${epNo(n)}` : e.name);
  const epNo = (n) => (anime || !arc ? n : n - arc.start + 1);
  let epInfo = $state(null);
  $effect(() => {
    const n = arcN;
    epInfo = null;
    const a = arcs?.find((x) => x.n === n);
    if (a) arcEpisodes(item, a).then((m) => { if (arcN === n) epInfo = m; });
  });
  const epOf = (n) => epInfo?.get(n);
  const today = new Date().toISOString().slice(0, 10);
  let shown = $state(30);
  // Episodes still to air, with when: listed after the rest, to know what's coming.
  const soon = $derived.by(() => {
    if (!arc) return [];
    const out = [];
    for (let n = arc.start; n <= arc.end; n++) { const e = epOf(n); if (e?.aired && e.aired > today) out.push([n, e]); }
    return out;
  });
  const airs = (d) => new Date(d + "T12:00:00").toLocaleDateString(undefined, { day: "numeric", month: "short", ...(d.slice(0, 4) !== today.slice(0, 4) ? { year: "numeric" } : {}) });
  const epNums = $derived.by(() => {
    if (!arc) return [];
    const out = [];
    for (let n = arc.start; n <= arc.end; n++) { const e = epOf(n); if (!e?.aired || e.aired <= today) out.push(n); }
    return out;
  });
  // Downloads for this title: the search that led here, or one run when the page opens, and any for an episode or arc
  // searched since; by episode and by arc.
  let pool = $state([]);
  // svelte-ignore state_referenced_locally
  if (group) arcsOf(item).then((a) => { if (a) add(group.versions.filter((v) => v.d.series && sameYears(v))); });
  // This title's releases: by its name, either half of it ("Night Blade", "Yoru no Ken"), or its name and an
  // arc's; not a remake from another year (its live-action remake), nor a film.
  const names = $derived([item.title, ...item.title.split(/:\s*/)].filter((n) => n.length >= 4));
  const sameYears = (v) => !v.d.year || !item.year || Math.abs(+v.d.year - +item.year) <= 1 || (v.d.season ?? 0) >= 3 || (v.d.absolute ?? 0) > 100;
  const mineOnly = (results) => groupReleases(results.map((r) => ({ r, d: describe(r.title, r.via) })))
    .filter((g) => ofTitle(g.title, names, arcs)).flatMap((g) => g.versions).filter((v) => (v.d.series || /\b(complete|batch)\b/i.test(v.r.title)) && sameYears(v));
  const pad = (n) => String(n).padStart(2, "0");
  const plain = $derived(item.title.replace(/[:!?'’.,]/g, " ").replace(/\s+/g, " ").trim());
  function add(vs) {
    const have = new Set(pool.map((v) => v.r.hash || v.r.link));
    pool = [...pool, ...vs.filter((v) => !have.has(v.r.hash || v.r.link))];
  }
  // The title's own search, which every arc's count waits for, so the count doesn't change as it comes in.
  let allFound = Promise.resolve();
  function findAll() { allFound = findReleases(plain, "tv", [], scope).then((r) => add(mineOnly(r))).catch(() => {}); }
  const byEp = $derived.by(() => {
    const m = new Map();
    if (arcs) for (const v of pool) { const n = arcEp(v.d, arcs, v.r.title); if (n != null) m.set(n, [...(m.get(n) || []), v]); }
    return m;
  });
  // Batches across arcs, and the complete series.
  const resOf = (vs) => RES_ORDER.filter((r) => r !== "Unknown" && vs.some((v) => v.d.res === r)).slice(0, 2).join(" · ");
  let busy = $state(null); // the episode (a number) or arc ("arc") being searched
  const asGroup = (versions) => ({ title: item.title, kind: "tv", year: item.year, versions, count: versions.length });
  // Episodes already on the NAS, by number straight through: marked, not offered again.
  let fetched = $state([]);
  // svelte-ignore state_referenced_locally
  if (item.kind === "tv" && !have) get("api/library").then((d) => (fetched = (d?.entries || []).filter((e) => e.kind === "tv" && norm(e.title) === norm(item.title)))).catch(() => {});
  const library = $derived(have || fetched);
  // Each episode here, by its number straight through: the file to play.
  const ownedBy = $derived.by(() => {
    const m = new Map();
    if (arcs) for (const e of library) { const n = e.episode ? placeOf({ season: e.season, episode: e.episode }, arcs)?.from : null; if (n && !m.has(n)) m.set(n, e); }
    return m;
  });
  const owned = $derived(new Set(ownedBy.keys()));
  // Opened on the arc or season of the newest episode here, if any, until another is picked.
  let chose = false;
  $effect(() => { if (!chose && arcs && ownedBy.size) { const a = arcOfEp(arcs, Math.max(...ownedBy.keys())); if (a) untrack(() => (arcN = a.n)); } });
  // Packs found, on opening them, not to have an episode their names promised: "link|episode".
  let notIn = $state(new Set());
  // Room on the NAS: nothing bigger is offered.
  let free = $state(0);
  get("api/health").then((h) => (free = h?.drive?.free || 0)).catch(() => {});
  const fits = (v) => !free || (v.r.size || 0) < free * 0.95;
  // Packs with this episode in them that are no bigger than its arc (a batch of it, or the arc whole): never the
  // whole series or several arcs, which can run to hundreds of gigabytes for one episode. Smallest first.
  const covering = (n) => {
    const a = arcs && arcOfEp(arcs, n);
    if (!a) return [];
    return pool.filter((v) => { const p = placeOf(v.d, arcs, v.r.title); return p && p.from < p.to && p.from <= n && p.to >= n && p.from >= a.start - 2 && p.to <= a.end + 2 && fits(v) && !notIn.has(`${v.r.link}|${n}`); })
      .toSorted((x, y) => (x.r.size || 0) - (y.r.size || 0) || (y.r.seeders || 0) - (x.r.seeders || 0));
  };
  // How the NAS finds this episode's file in a pack: by its number straight through, or its season and number.
  // Also by its place in the pack, as packs number their own files ("S03E05" in a pack of what the film database
  // calls season 4; "44" in a pack of the Thousand-Year Blood War).
  function wantOf(n, v) {
    const s = arcs.seasons?.find((x) => n >= x.start && n <= x.end);
    const pairs = s ? [{ season: s.n, episode: n - s.start + 1 }] : [];
    const p = v && placeOf(v.d, arcs, v.r.title);
    if (p && p.from <= n && p.to >= n) pairs.push({ season: v.d.season || 1, episode: n - p.from + 1 });
    return { absolute: n, pairs };
  }
  async function getEp(n) {
    let vs = byEp.get(n);
    // Not known on its own: searched for on its own first, even when its arc's pack has it.
    if (!vs?.length) {
      busy = n;
      // Every way episodes are named: straight through ("Tide Seekers 51", "Tide Seekers 051"), and by season
      // ("Tide Seekers S01E51"); batches holding it turn up under the first two.
      const s = arcs.seasons?.find((x) => n >= x.start && n <= x.end);
      const [first, ...also] = [...new Set([...qFor(n), `${plain} ${n}`, ...(s ? [`${plain} S${pad(s.n)}E${pad(n - s.start + 1)}`] : [])])];
      try { add(mineOnly(await findReleases(first, "tv", also.slice(0, 3), scope))); } catch (err) { toast(err.message || "The search didn't work."); }
      busy = null;
      vs = byEp.get(n);
    }
    const packs = covering(n);
    // Its own downloads, and when they're barely shared, its arc's pack too.
    if (vs?.length) {
      const weak = Math.max(...vs.map((v) => v.r.seeders || 0)) < 5 && packs.length;
      const all = weak ? [...vs, ...packs] : vs;
      openLayer("title", { group: asGroup(all), info, pick: { label: epLabel(n), sub: [epOf(n)?.name, weak ? `Also in its ${unit}'s pack` : ""].filter(Boolean).join(" · "), versions: all, episode: (v) => wantOf(n, v), notIn: (link) => (notIn = new Set([...notIn, `${link}|${n}`])) } });
      return;
    }
    if (packs.length) openLayer("title", { group: asGroup(packs), info, pick: { label: epLabel(n), sub: `Not shared on its own: only this episode is taken from its ${unit}'s pack.`, versions: packs, episode: (v) => wantOf(n, v), notIn: (link) => (notIn = new Set([...notIn, `${link}|${n}`])) } });
    else toast(`No downloads for episode ${n} on your sites yet.`);
  }
  async function getArc() {
    const a = arc;
    if (looked[a.n] !== "done") { busy = "arc"; await lookArc(a); busy = null; }
    const vs = wholeOf(a);
    if (vs.length) openLayer("title", { group: asGroup(vs), info, pick: { label: a.name, sub: `Episodes ${a.start}–${a.end}`, versions: vs } });
    else toast(`No whole-${unit} download of ${a.name} yet. Get its episodes one by one.`);
  }
  // An arc's downloads, looked for as soon as it's opened (by its name, its range, and its season where it is one),
  // so its episodes show which can be had, and Get opens at once.
  let looked = $state({}); // arc number: "busy" or "done"
  const looking = {}; // arc number: its search, once started, so a second ask waits for the same one
  const arcQueries = (a) => {
    const s = arcs.seasons?.find((x) => x.start === a.start && x.end === a.end);
    const named = arcs.seasons?.find((x) => a.start >= x.start && a.end <= x.end && !/^season \d+$/i.test(x.name) && x.name !== a.name);
    // Batches are named by their first episode ("Tide Seekers - 0892 ~ 1089"), so that's asked for too.
    const arcName = a.name.replace(/\s*\b(arc|saga)\b/gi, "");
    // An arc named with the show's own name ("Tokyo Ghoul:re 2nd Season") isn't given it twice.
    return [norm(arcName).startsWith(norm(item.title)) ? arcName : `${plain} ${arcName}`, [qFor(a.start)[0], `${plain} ${a.start}-${a.end}`, ...(s ? [`${plain} S${pad(s.n)}`] : []), ...(named ? [`${plain} ${named.name}`] : [])].slice(0, 3)];
  };
  function lookArc(a) {
    return (looking[a.n] ??= searchArc(a));
  }
  async function searchArc(a) {
    looked[a.n] = "busy";
    const [q, also] = arcQueries(a);
    try { add(mineOnly(await findReleases(q, "tv", also, scope))); } catch { /* episodes are still searched one by one */ }
    await allFound;
    looked[a.n] = "done";
    if (arcN === a.n) probe(a);
  }
  $effect(() => { if (arc && searching) untrack(() => { lookArc(arc); if (looked[arc.n] === "done") probe(arc); }); });

  // Then every episode still not found is looked for by its own number, four at a time and one search at a time, so
  // the Pi isn't swamped: a site answers only with its newest results, so an arc's searches never reach them all.
  // Each episode then shows whether it can be had.
  let checked = $state({}); // episode number: looked for on its own
  let probing = $state(null); // { arc, done, total }
  const total = $derived(arcs ? arcs.at(-1).end : 0);
  // How this show's releases number episodes, from those already found: by season ("S25E10"), or straight through
  // ("Tide Seekers - 1158"); both are searched until it's clear.
  const style = $derived.by(() => {
    let through = 0, bySeason = 0;
    for (const v of pool) {
      const d = v.d;
      if (d.absTo || d.episode == null) continue;
      if (d.absolute != null) through++;
      else if (d.season >= 1) bySeason++;
    }
    return through > bySeason * 2 ? "through" : bySeason > through * 2 ? "season" : "both";
  });
  // The searches for one episode: within a named part of a long series ("Ashfall Thousand-Year War 45"), or
  // as this show's releases number it.
  function qFor(n) {
    const s = arcs.seasons?.find((x) => n >= x.start && n <= x.end);
    if (s && s.start > 1 && !arcs[0].season && !/^season \d+$/i.test(s.name) && norm(s.name) !== norm(item.title)) return [`${plain} ${s.name} ${n - s.start + 1}`];
    const through = `${plain} ${total >= 100 && n < 100 ? String(n).padStart(3, "0") : n}`;
    const season = s ? `${plain} S${pad(s.n)}E${pad(n - s.start + 1)}` : null;
    if (season && !anime) return [season];
    if (!season || style === "through") return [through];
    return style === "season" ? [season] : [through, season];
  }
  const missing = (n) => !owned.has(n) && !byEp.has(n) && !covering(n).length;
  async function probe(a) {
    if (probing) return;
    const todo = () => (arcN === a.n ? epNums.filter((n) => missing(n) && !checked[n]) : []);
    let list = todo();
    if (!list.length) return;
    probing = { arc: a.n, done: 0, total: list.length };
    while (list.length) {
      // Up to four searches a time: four episodes, or two where each is searched both ways.
      const chunk = [], qs = [];
      for (const n of list) { const q = qFor(n); if (qs.length + q.length > 4) break; chunk.push(n); qs.push(...q); }
      try { add(mineOnly(await findReleases(qs[0], "tv", qs.slice(1), scope))); } catch { /* shown as not found; a tap searches again */ }
      for (const n of chunk) checked[n] = true;
      probing.done += chunk.length;
      list = todo();
    }
    probing = null;
    if (arc && arc.n !== a.n && looked[arc.n] === "done") probe(arc);
  }
  // Done looking at the arc shown: its own searches back, and each episode not found looked for on its own.
  const checked_ = $derived(!!arc && looked[arc.n] === "done" && probing?.arc !== arc.n);
  const found = $derived(arc ? epNums.filter((n) => owned.has(n) || byEp.has(n) || covering(n).length).length : 0);
  // A whole arc's download: one that has all of it, from its first episode to the last one out, and no other arc's.
  const wholeOf = (a) => {
    if (!arcs) return [];
    const last = a === arc && epNums.length ? epNums.at(-1) : a.end;
    // Releases and the film database can draw an arc's edges an episode or two apart (Wano: 892–1088, or 1089).
    return pool.filter((v) => { const p = placeOf(v.d, arcs, v.r.title); return p && p.from < p.to && Math.abs(p.from - a.start) <= 2 && p.to >= last - 1 && p.to <= a.end + 2 && fits(v); })
      .toSorted((x, y) => (y.r.seeders || 0) - (x.r.seeders || 0));
  };
  const wholeWord = $derived(anime && arc && !/^season \d+$/i.test(arc.name) ? "Whole arc" : "Whole season");
  const whole = $derived(arc && looked[arc.n] === "done" ? wholeOf(arc) : []);
  function pickArc(n) { chose = true; arcN = n; shown = 30; }

  // The obvious next episode, for the page's main button: the one after the newest here; else, for a series still
  // airing, its newest out; else the first.
  const labelOf = (n) => { const a = arcs && arcOfEp(arcs, n); return anime || !a ? `Ep ${n}` : single ? `Episode ${n}` : `S${a.n} E${n - a.start + 1}`; };
  $effect(() => {
    if (!arcs) { nextLabel = ""; return; }
    const top = ownedBy.size ? Math.max(...ownedBy.keys()) : 0;
    nextLabel = top ? (top < arcs.at(-1).end ? labelOf(top + 1) : "") : airing ? "newest episode" : labelOf(1);
  });
  export async function getNext() {
    if (!arcs) return;
    const top = ownedBy.size ? Math.max(...ownedBy.keys()) : 0;
    let n = top ? top + 1 : 1;
    if (!top && airing) {
      // The newest out: the last arc's episodes, by when they aired.
      const last = arcs.at(-1);
      const eps = await arcEpisodes(item, last).catch(() => null);
      n = last.start;
      for (let k = last.start; k <= last.end; k++) { const e = eps?.get(k); if (!e?.aired || e.aired <= today) n = k; }
    }
    const a = arcOfEp(arcs, n);
    if (!a) return;
    pickArc(a.n);
    el?.scrollIntoView({ behavior: "smooth", block: "start" });
    getEp(n);
  }
  function showMore() { shown += 50; if (arc && looked[arc.n] === "done") probe(arc); }
  // The list carries on as it's scrolled: the next episodes come in before the end is reached, no button to tap.
  const more = (node) => {
    const io = new IntersectionObserver((seen) => { if (seen.some((x) => x.isIntersecting) && epNums.length > shown) showMore(); }, { rootMargin: "900px 0px" });
    io.observe(node);
    return { destroy: () => io.disconnect() };
  };

</script>

{#if arcs && arc}
    <!-- The arc or season as the heading (a tap switches it), the whole of it to get beside it; under it, for anime,
         its episodes' numbers, and while it looks, a bar. -->
    <div class="arc-head" bind:this={el}>
      {#if arcs.length > 1}
        <label class="arc-pick">
          <select value={arcN} onchange={(ev) => pickArc(+ev.currentTarget.value)} aria-label={anime ? "Arc" : "Season"}>
            {#each arcs as a (a.n)}<option value={a.n}>{a.name}</option>{/each}
          </select>
          <span class="arc-pick-name" aria-hidden="true">{arc.name}</span><Icon name="next" />
        </label>
      {:else}<h3 class="arc-pick-name arc-one">{arc.name}</h3>{/if}
      {#if whole.length}<button class="arc-whole" disabled={busy != null} onclick={getArc}><Icon name="download" />{wholeWord}</button>{/if}
    </div>
    <div class="arc-bar" data-checked={checked_ || undefined}>
      {#if anime}<span class="arc-range">Ep {arc.start}–{arc.end}</span>{/if}
      {#if !checked_ && searching}
        <div class="arc-progress on" class:sliding={looked[arc.n] !== "done"} role="progressbar" aria-label="Looking for downloads"
          aria-valuemin="0" aria-valuemax="100" aria-valuenow={probing?.arc === arc.n ? Math.round((probing.done / probing.total) * 100) : 0}>
          <i style:width={probing?.arc === arc.n ? `${Math.max(6, (probing.done / probing.total) * 100)}%` : undefined}></i>
        </div>
      {/if}
    </div>
    <div class="episodes arc-episodes">
      {#each epNums.slice(0, shown) as n (n)}
        {@const e = epOf(n)}
        {@const mine = ownedBy.get(n)}
        {@const vs = mine ? null : byEp.get(n)}
        {@const pack = vs || mine ? null : covering(n)[0]}
        {@const big = !!pack}
        {@const gone = !vs && !big && checked[n]}
        <div class="episode" class:ep-missing={gone}>
          <button class="episode-open" onclick={() => (mine ? (play ? play(mine, e) : toast(`Episode ${n} is already on your NAS.`)) : searching ? getEp(n) : null)} aria-label={mine ? `Play ${epLabel(n)}` : searching ? `Get ${epLabel(n)}` : nameOf(n, e)}>
            <span class="episode-still" style:background-image={e?.still ? `url("${e.still}")` : undefined}><i class="ep-no">{epNo(n)}</i></span>
            <span class="episode-text">
              <b>{nameOf(n, e)}</b>
              {#if e?.overview}<small>{e.overview}</small>{/if}
              <small class="episode-meta">{#if mine}<i class="pill-owned">Downloaded</i>{:else if gone}<i class="pill-unavailable">Unavailable</i>{/if}{[e?.runtime ? hours(e.runtime) : "", mine ? detail?.(mine) || "" : vs ? resOf(vs) : big ? resOf([pack]) : ""].filter(Boolean).join(" · ")}</small>
            </span>
          </button>
          {#if mine}
            {#if menu}<button class="more" aria-label="More for {epLabel(n)}" onclick={() => menu(mine, e)}><Icon name="more" /></button>
            {:else}<button class="more ep-get ready" aria-label="Play {epLabel(n)}" onclick={() => (play ? play(mine, e) : null)}><Icon name="play" /></button>{/if}
          {:else if searching}
            <button class="more ep-get" class:ready={!!vs || big} aria-label="Get {epLabel(n)}" disabled={busy != null} onclick={() => getEp(n)}>{#if busy === n}<span class="subs-spin"></span>{:else}<Icon name="download" />{/if}</button>
          {/if}
        </div>
      {/each}
    </div>
    {#if epNums.length > shown}<div class="ep-more" use:more aria-hidden="true"></div>
    {:else if soon.length}
      <div class="episodes arc-episodes arc-soon">
        {#each soon as [n, e] (n)}
          <div class="episode ep-soon">
            <span class="episode-open">
              <span class="episode-still" style:background-image={e.still ? `url("${e.still}")` : undefined}><i class="ep-no">{epNo(n)}</i></span>
              <span class="episode-text">
                <b>{nameOf(n, e)}</b>
                <small class="episode-meta"><i class="pill-soon">Airs {airs(e.aired)}</i></small>
              </span>
            </span>
          </div>
        {/each}
      </div>
    {/if}
{/if}
