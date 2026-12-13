<script>
  // A title not on the NAS yet, from Discover or from search: what it is, at a glance and then in depth (cast, trailer,
  // more like it). Get, which opens its downloads in a panel over the page, is only on a title someone searched for
  // themselves: a suggestion from Discover or More like this never offers to download.
  import Icon from "../common/Icon.svelte";
  import Extras from "./Extras.svelte";
  import EpisodeGuide from "./EpisodeGuide.svelte";
  import { closeLayer, navigate, openLayer } from "../../helpers/router.svelte.js";
  import { toast, ui } from "../../helpers/data.svelte.js";
  import { hours, playItem } from "../../helpers/media.js";
  import { describe, groupReleases, norm } from "../../helpers/titles.js";
  import { findReleases, tmdbDetails } from "../../helpers/discover.js";
  import { loadMyList, onMyList, toggleMyList } from "../../helpers/mylist.svelte.js";
  loadMyList();

  let { item, group = null, order = undefined } = $props();
  // svelte-ignore state_referenced_locally
  const searched = !!group;
  const canGet = $derived(searched && !!ui.me?.downloads);
  let more = $state(null);
  // svelte-ignore state_referenced_locally
  if (item.id) tmdbDetails(item).then((d) => (more = d));
  const info = $derived(item.id ? item : null);
  // A series' episodes (every season or arc), from the shared list below the overview; it tells this page its arcs.
  let arcs = $state(null);
  const anime = $derived(!!arcs?.anime);
  const unit = $derived(anime ? "arc" : "season");
  let aboutOpen = $state(false);
  let episodesEl = $state();
  let guide = $state();
  let nextLabel = $state(""); // a series' obvious next episode, for Get

  // Get: the usual search, narrowed to this title, opened as its versions.
  let finding = $state(false);
  async function get() {
    // A series: its obvious next episode (after the newest here, its newest out, or its first), from its list.
    if (arcs) { guide?.getNext(); return; }
    if (group) { openLayer("title", { group, info, order }); return; }
    finding = true;
    try {
      const film = item.kind === "movie";
      const results = await findReleases(item.title, film ? "movie" : "tv", film && item.year ? [`${item.title} ${item.year}`] : [], item.anime || more?.anime ? "anime" : "general");
      const want = norm(item.title);
      const groups = groupReleases(results.map((r) => ({ r, d: describe(r.title, r.via) })));
      const found = groups.filter((g) => g.kind === item.kind && norm(g.title) === want && (!film || !g.year || !item.year || g.year === item.year))
        .sort((a, b) => b.count - a.count)[0];
      if (found) group = found;
      if (found) openLayer("title", { group: found, info });
      else toast(`No downloads for ${item.title} yet. Add it to My List and look again later.`);
    } catch (err) {
      toast(err.message || "The search didn't work.");
    }
    finding = false;
  }
  const meta = $derived([anime ? "Anime" : item.kind === "tv" ? "Series" : "Film", item.year,
    arcs ? `${arcs.length > 1 ? `${arcs.length} ${unit}s · ` : ""}${arcs.at(-1).end.toLocaleString()} episodes` : more?.runtime ? hours(more.runtime) : more?.seasons ? `${more.seasons} ${more.seasons === 1 ? "season" : "seasons"}` : "",
    item.rating ? `★ ${item.rating.toFixed(1)}` : ""].filter(Boolean).join(" · "));
</script>

<div class="title-page dp" role="dialog" aria-modal="true" aria-label={item.title}>
  <section class="dp-hero" style:--poster={item.posterLarge || item.poster ? `url("${item.posterLarge || item.poster}")` : "none"} style:--backdrop={item.backdrop ? `url("${item.backdrop}")` : "none"}>
    <button class="round tp-back" aria-label="Back" onclick={() => closeLayer()}><Icon name="back" /></button>
    <div class="dp-hero-text">
      <h2>{item.title}</h2>
      <p class="lib-meta">{meta}</p>
      {#if more?.genres.length}<p class="dp-genres">{more.genres.join(" · ")}</p>{/if}
      <!-- As on the films already here: the main action, then the quieter ones as labelled icons in one row. -->
      <div class="title-actions">
        {#if canGet}<button class="lib-play dp-get" disabled={finding} onclick={() => get()}>
          {#if finding}<span class="subs-spin"></span>Searching…{:else}<Icon name="download" />{arcs && nextLabel ? `Get ${nextLabel}` : "Get"}{/if}
        </button>{/if}
        <div class="title-tools">
          {#if item.id}<button class="tool mylist-btn" class:on={onMyList(item.id)} aria-pressed={onMyList(item.id)} aria-label={onMyList(item.id) ? "Remove from My List" : "Add to My List"} onclick={() => toggleMyList(item)}><Icon name={onMyList(item.id) ? "check" : "plus"} /><span>My List</span></button>{/if}
          {#if more?.trailer}<a class="tool" href={more.trailer} target="_blank" rel="noopener noreferrer"><Icon name="video" /><span>Trailer</span></a>{/if}
        </div>
      </div>
    </div>
  </section>
  <div class="dp-body">
    {#if more?.tagline}<p class="dp-tagline">{more.tagline}</p>{/if}
    {#if item.overview}
      {#if arcs}<button class="dp-about clamp" class:open={aboutOpen} onclick={() => (aboutOpen = !aboutOpen)}>{item.overview}</button>
      {:else}<p class="dp-about">{item.overview}</p>{/if}
    {/if}
    {#if item.kind === "tv" && item.id}<EpisodeGuide bind:this={guide} {item} {group} searching={canGet} airing={!!more?.airing} bind:arcs bind:el={episodesEl} bind:nextLabel play={(it) => playItem(it)} />{/if}
    <Extras {more} />
    <p class="tp-credit">Details and images from TMDB.</p>
  </div>
</div>
