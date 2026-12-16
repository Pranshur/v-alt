<script>
  // Getting a film or series: a panel over its page, with every release the search found. A film: pick the quality,
  // then the download. A series: pick the season, then the whole season or an episode, then the same. Anime goes by
  // arc instead (Tide Seekers: First Sea, Sand Coast, … Last Isle), its episodes numbered straight through. A film's panel
  // ends by saying it's on its way; a series' stays open, for more episodes.
  import Icon from "../common/Icon.svelte";
  import { bytes, failed, post, toast } from "../../helpers/state.svelte.js";
  import { closeLayer, navigate } from "../../helpers/state.svelte.js";
  import { askConfirm } from "../../helpers/state.svelte.js";
  import { CAM, RES_ORDER } from "../../helpers/logic.js";
  import { RES_NOTE, castNote as castOf, health, qualitiesOf as qualities, resName, sizeSpan as span, suggestedQuality as suggested } from "../../helpers/logic.js";
  import { arcEpisodes, arcsOf, seasonDetails } from "../../helpers/media.svelte.js";
  import { arcEp, arcKey } from "../../helpers/logic.js";
  import { describe, groupReleases, norm } from "../../helpers/logic.js";
  import { findReleases } from "../../helpers/media.svelte.js";


  let { group, info = null, order = (a, b) => b.r.seeders - a.r.seeders, arc = null, pick = null } = $props();
  // pick: just one episode's or one arc's downloads ({ label, sub, versions }), from an anime's page.
  let started = $state(null); // a film's download, once it's on its way: "new" or "already"
  const name = $derived(info?.title || group.title);
  const year = $derived(info?.year || group.year);
  const series = $derived((info?.kind || group.kind) === "tv");

  // Choosing a download, in two steps: first the picture quality (with what each costs in size, and whether it plays
  // everywhere), then which download of it, the best pick on top: one that plays everywhere, then the best shared.
  let chosen = $state({}); // per list (the film, a season, an episode): the quality picked
  const qualitiesOf = (list) => qualities(list, order);

  // Anime: its arcs, from the film database, and where each release falls in them: an episode number straight
  // through ("1158", or "S01E1158"), an arc's own numbering ("S23E03"), a batch ("1043-1046"), or a whole arc ("S23").
  let arcs = $state(null);
  let extra = $state([]); // releases found by searching one arc
  $effect(() => { if (series && info?.id) arcsOf(info).then((a) => (arcs = a?.anime ? a : null)); });
  // The arc a release belongs to (a batch spanning arcs goes under Other), and its episode, if it's a single one.
  const keyOf = (v) => (arcs ? arcKey(v.d, arcs, v.r.title) : v.d.season ?? -1);
  const epOf = (v) => (arcs ? arcEp(v.d, arcs) : v.d.episode);

  // Series: one season (or arc) at a time (-1 holds releases with no season number), latest first.
  const bySeason = $derived.by(() => {
    const m = new Map();
    for (const v of [...group.versions, ...extra]) {
      const k = keyOf(v);
      if (!m.has(k)) m.set(k, []);
      m.get(k).push(v);
    }
    return m;
  });
  // Seasons in order, then Specials (season 0), then Other. Every arc of an anime, found in this search or not.
  const seasonKeys = $derived([...new Set([...bySeason.keys(), ...(arcs || []).map((a) => a.n)])].sort((a, b) => (a <= 0) - (b <= 0) || (a === -1) - (b === -1) || a - b));
  const seasonName = (k) => {
    if (k === -1) return "Other";
    if (k === 0) return "Specials";
    const a = arcs?.find((x) => x.n === k);
    return a ? `${a.name} · ${a.start}–${a.end}` : `Season ${k}`;
  };
  const arcWord = $derived(arcs ? "arc" : "season");
  const shortName = (k) => (arcs?.find((x) => x.n === k)?.name || seasonName(k).toLowerCase());
  // svelte-ignore state_referenced_locally
  let picked = $state(arc);
  const season = $derived(bySeason.has(picked) || arcs?.some((a) => a.n === picked) ? picked : (seasonKeys.findLast((k) => k > 0 && bySeason.has(k)) ?? seasonKeys[0]));
  const inSeason = $derived(bySeason.get(season) || []);
  const packs = $derived(inSeason.filter((v) => epOf(v) == null));
  const episodes = $derived.by(() => {
    const m = new Map();
    for (const v of inSeason) { const n = epOf(v); if (n != null) m.set(n, [...(m.get(n) || []), v]); }
    return [...m].sort((a, b) => a[0] - b[0]).map(([n, list]) => ({ n, list, res: RES_ORDER.filter((r) => list.some((v) => v.d.res === r)) }));
  });
  // Whole season or episodes. Both are always offered; a season still airing usually has no whole-season download
  // yet, so it opens on its episodes and says so if Whole season is picked.
  let mode = $state(null);
  const view = $derived(!episodes.length ? "season" : mode ?? (packs.length ? "season" : "episodes"));
  let open = $state(null);
  // Episode names from the film database, for the season shown.
  let epNames = $state(null);
  $effect(() => {
    const s = season;
    epNames = null;
    const a = arcs?.find((x) => x.n === s);
    if (info && s >= 0) (a ? arcEpisodes(info, a) : seasonDetails(info, s)).then((m) => { if (season === s) epNames = m; });
  });
  function pickSeason(k) {
    picked = k;
    open = null;
    mode = null;
  }

  // An arc this search didn't reach (the usual search finds the newest episodes): searched by its name and its
  // last episode, and what turns up is added here.
  let arcSearching = $state(null);
  let arcSearched = $state(new Set());
  async function searchArc(k) {
    const a = arcs.find((x) => x.n === k);
    arcSearching = k;
    try {
      const results = await findReleases(`${name} ${a.name}`, "tv", [`${name} ${a.end}`, `${name} ${a.start}`], "anime");
      const have = new Set([...group.versions, ...extra].map((v) => v.r.hash || v.r.link));
      const mine = groupReleases(results.map((r) => ({ r, d: describe(r.title, r.via) })))
        .filter((g) => g.kind === "tv" && norm(g.title) === norm(group.title))
        .flatMap((g) => g.versions).filter((v) => !have.has(v.r.hash || v.r.link));
      extra = [...extra, ...mine];
    } catch (err) {
      failed(err);
    }
    arcSearched = new Set([...arcSearched, k]);
    arcSearching = null;
  }

  // A pack picked for one episode brings just that episode: the NAS skips its other files.
  const isPack = (d) => !!(d.absTo || d.seasonPart || (d.season != null && d.episode == null && d.absolute == null));
  let getting = $state(null); // the link of a pack whose episode is being picked out
  let taken = $state(null); // { file, size }: the one episode taken from a pack
  let gone = $state(new Set()); // packs found not to have the episode
  function get(r, d) {
    const one = pick?.episode && d && isPack(d);
    if (one) getting = r.link;
    // Films and series sort themselves: the film database knows which this is, so nobody is asked.
    post("api/torrent-search/get", { link: r.link, kind: info ? (series ? "tv" : "movie") : "", ...(one ? { episode: pick.episode({ r, d }) } : {}) })
      .then((res) => {
        getting = null;
        if (res.file) taken = { file: res.file, size: res.size };
        if (!series || pick) { started = res.duplicate ? "already" : "new"; return; }
        toast(res.duplicate ? "Already downloading" : "Downloading. It'll be in your Library.", { label: "View", run: () => navigate("#/library/tv") });
      })
      .catch((err) => {
        getting = null;
        // Not in the pack after all: said, and the pack isn't offered for it again.
        if (one && err.status === 404) {
          gone = new Set([...gone, r.link]);
          pick.notIn?.(r.link);
          toast(`That pack doesn't have ${pick.label} after all.`);
          return;
        }
        // In it, but not as a file of its own (zipped, or not split by episode): the whole pack, only if asked for.
        if (one && err.status === 422) {
          askConfirm({ title: "Download the whole pack?", text: `${pick.label} isn't a separate file in this pack, so it can only come with the rest of it (${bytes(r.size || 0)}).`, action: "Download pack",
            run: () => post("api/torrent-search/get", { link: r.link, kind: series ? "tv" : "movie" }).then((res) => (started = res.duplicate ? "already" : "new")).catch(failed) });
        } else failed(err);
      });
  }
</script>

<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
<div class="dl-scrim" onclick={(ev) => { if (ev.target === ev.currentTarget) closeLayer(); }}>
<div class="dl-sheet versions" role="dialog" aria-modal="true" aria-label="Get {name}">
  <div class="dl-grab" aria-hidden="true"></div>
  {#if started}
    <div class="dl-done">
      <span class="dl-done-mark"><Icon name="check" /></span>
      <b>{started === "already" ? `${pick ? `${name} ${pick.label}` : name} is already downloading` : `Downloading ${pick ? `${name} ${pick.label}` : name}`}</b>
      <p>{#if taken}Just this episode ({bytes(taken.size)}), not the rest of the pack. {/if}It shows in your Library as it comes in, and on the TV once it's done.</p>
      <div class="dl-done-actions">
        <button class="lib-play" onclick={() => navigate("#/library/mine")}>View in Library</button>
        <button class="lib-info dp-trailer" onclick={() => closeLayer()}>Done</button>
      </div>
    </div>
  {:else if pick}
  <div class="dl-head">
    <div class="dl-head-text">
      <h2>Get {pick.label}</h2>
      <p>{[name, pick.sub].filter(Boolean).join(" · ")}</p>
      {#if getting}<p class="dl-picking"><span class="subs-spin"></span>Getting just this episode from the pack…</p>{/if}
    </div>
    <button class="round" aria-label="Close" onclick={() => closeLayer()}><Icon name="close" /></button>
  </div>
    {@render chooser(pick.versions.filter((v) => !gone.has(v.r.link)), "pick")}
  {:else}
  <div class="dl-head">
    <div class="dl-head-text">
      <h2>Get {name}</h2>
      <p>{[series ? "Series" : "Film", year, `${group.count} ${group.count === 1 ? "download" : "downloads"} found`].filter(Boolean).join(" · ")}</p>
    </div>
    <button class="round" aria-label="Close" onclick={() => closeLayer()}><Icon name="close" /></button>
  </div>
    {#if series}
      <div class="tp-season-bar">
        <label class="tp-season">
          <select value={season} onchange={(ev) => pickSeason(+ev.currentTarget.value)} aria-label={arcs ? "Arc" : "Season"}>
            {#each seasonKeys as k (k)}<option value={k}>{seasonName(k)}</option>{/each}
          </select>
          <Icon name="next" />
        </label>
        {#if episodes.length && season !== -1}
          <div class="seg" role="tablist" aria-label="Whole season or episodes">
            <button role="tab" aria-selected={view === "season"} onclick={() => (mode = "season")}>Whole {arcWord}</button>
            <button role="tab" aria-selected={view === "episodes"} onclick={() => (mode = "episodes")}>Episodes</button>
          </div>
        {/if}
      </div>
      {#if view === "season"}
        {#if packs.length}
          <p class="tp-hint">{season === -1 ? (arcs ? "Batches that span more than one arc, and releases without a number." : "Releases without a season number.") : `All of ${shortName(season)} in one download.`}</p>
          {@render chooser(packs, `s${season}`)}
        {:else if arcs && !inSeason.length}
          {#if arcSearched.has(season)}
            <p class="tp-hint">Nothing for {shortName(season)} on your sites. Older arcs are often only shared in big batches, under Other.</p>
          {:else}
            <p class="tp-hint">This search didn't reach {shortName(season)}.</p>
            <button class="lib-play tp-arc-search" disabled={arcSearching != null} onclick={() => searchArc(season)}>
              {#if arcSearching === season}<span class="subs-spin"></span>Searching…{:else}<Icon name="search" />Search {shortName(season)}{/if}
            </button>
          {/if}
        {:else}
          <p class="tp-hint">No whole-{arcWord} download of {shortName(season)} yet. It usually turns up once the {arcWord} has finished; until then, pick its episodes.</p>
        {/if}
      {:else}
        <div class="tp-episodes">
          {#each episodes as e (e.n)}
            <button class="tp-episode" aria-expanded={open === e.n} onclick={() => (open = open === e.n ? null : e.n)}>
              <span class="tp-ep-num">{e.n}</span>
              <span class="tp-ep-text"><b>{epNames?.get(e.n)?.name || `Episode ${e.n}`}</b><small>{e.res.map((r) => (r === "Unknown" ? "Other" : r)).join(" · ")} · {e.list.length} {e.list.length === 1 ? "version" : "versions"}</small></span>
              <Icon name="next" />
            </button>
            {#if open === e.n}<div class="tp-ep-versions">{@render chooser(e.list, `e${season}:${e.n}`)}</div>{/if}
          {/each}
        </div>
      {/if}
    {:else}
      {@render chooser(group.versions, "all")}
    {/if}
  {/if}
</div>
</div>

{#snippet chooser(list, key)}
  {@const qs = qualitiesOf(list)}
  {@const pick = qs.length === 1 ? qs[0].res : chosen[key]}
  {#if !pick}
    <p class="tp-hint">Which quality?</p>
    <div class="dl-qualities">
      {#each qs as q (q.res)}
        <button class="dl-quality" onclick={() => (chosen[key] = q.res)}>
          <span class="dl-q-name">{resName(q.res)}{#if q.res === suggested(qs)}<i class="dl-tag">Suggested</i>{/if}</span>
          <span class="dl-q-note">{RES_NOTE[q.res]}</span>
          <span class="dl-q-meta">{[span(q), `${q.count} ${q.count === 1 ? "download" : "downloads"}`].filter(Boolean).join(" · ")}</span>
          <span class="dl-q-play">{#if q.easy}<i class="dot lvl-good"></i>Plays everywhere{:else}<span class="vlc-cone inline"><Icon name="cone" /></span>Plays in VLC{/if}</span>
          <span class="dl-q-play">{@render castNote(q.cast, true)}</span>
        </button>
      {/each}
    </div>
  {:else}
    {@const q = qs.find((x) => x.res === pick)}
    {#if qs.length > 1}<button class="dl-back" onclick={() => (chosen[key] = null)}><Icon name="back" />{resName(pick)} · change quality</button>{/if}
    <div class="dl-list">
      {#each q.list as v, i (v.r.link + i)}{@render version(v, i === 0)}{/each}
    </div>
  {/if}
{/snippet}

<!-- Whether an older Chromecast shows it (some of a quality's downloads, or this one); unsure when the name doesn't say. -->
{#snippet castNote(c, some)}
  {@const n = castOf(c, some)}
  <i class="dot{n[0] ? ` lvl-${n[0]}` : ""}"></i>{n[1]}
{/snippet}

{#snippet version(v, best)}
  {@const h = health(v.r.seeders)}
  <button class="dl-row tp-version" class:best disabled={getting != null} onclick={() => get(v.r, v.d)}>
    <span class="dl-main">
      {#if best}<span class="dl-best">Best pick</span>{/if}
      <b><span class:lvl-warning={CAM.includes(v.d.src)}>{v.d.src === "Unknown" ? "Unknown source" : v.d.src}</span> · {bytes(v.r.size || 0)}</b>
      <small><i class="dot lvl-{h[0]}"></i>{h[1]} · {v.r.seeders >= 100 ? "100+" : v.r.seeders} sharing · {v.r.via}</small>
      <small>{@render castNote(v.d.cast, false)}</small>
      <small class="dl-name">{v.r.title}</small>
    </span>
    {#if v.d.everywhere}<span class="dl-ok">Plays everywhere</span>{:else}<span class="vlc-cone inline" title="Plays in VLC" aria-label="Plays in VLC"><Icon name="cone" /></span>{/if}
    {#if getting === v.r.link}<span class="tp-get"><span class="subs-spin"></span></span>{:else}<span class="tp-get"><Icon name="download" /></span>{/if}
  </button>
{/snippet}
