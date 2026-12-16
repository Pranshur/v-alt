<script>
  // Discover: something to watch next. Today's trending title up front, then rows of trending, popular and top-rated
  // films or series (or both), and titles like the ones already on the NAS. A tap on something new shows what it is,
  // a tap on something already here opens it, to watch. Discover suggests what to watch; it never offers to download
  // (that's only for what someone searches for themselves), and has no "in cinemas now" or "new this week" rows.
  import Skeleton from "../common/Skeleton.svelte";
  import { ui, setGlow } from "../../helpers/state.svelte.js";
  import Icon from "../common/Icon.svelte";
  import { openLayer } from "../../helpers/state.svelte.js";
  import { detailsFor, groupLibrary, openTitle, ownedMatch } from "../../helpers/media.svelte.js";
  import { tmdbKey } from "../../helpers/logic.js";
  import { norm } from "../../helpers/logic.js";
  import { GENRES, animeList, byGenres, tmdbList } from "../../helpers/media.svelte.js";
  import { genres } from "../../helpers/media.svelte.js";
  import { loadMyList, myList } from "../../helpers/media.svelte.js";
  loadMyList();
  // My List, filtered like the rest of the page.
  const listed = $derived((myList.items || []).filter((x) => filter === "all" || filter === "anime" || x.kind === filter));

  let { entries = [], filter = "all", owned = [], carryOn = null } = $props();

  // What's already here, by name, so it can be marked; and the newest of it, for "Because you have…".
  const have = $derived(new Set((entries || []).map((e) => norm(e.title))));
  const newest = $derived(filter === "anime" ? [] : filter === "movie" ? groupLibrary(entries || [], "movie").slice(0, 2) : filter === "tv" ? groupLibrary(entries || [], "tv").slice(0, 2)
    : [...groupLibrary(entries || [], "movie").slice(0, 2), ...groupLibrary(entries || [], "tv").slice(0, 1)]);

  let rows = $state(null);
  // Why there's nothing: no key on the NAS, or the film database (or the NAS) out of reach for now. Tried again on
  // coming back to the app, on getting a connection, and by hand.
  let keyless = $state(false);
  let attempt = $state(0);
  const again = () => attempt++;
  $effect(() => {
    const onResume = () => { if (rows && !rows.length) again(); };
    window.addEventListener("online", onResume);
    window.addEventListener("vault-resumed", onResume);
    return () => { window.removeEventListener("online", onResume); window.removeEventListener("vault-resumed", onResume); };
  });
  $effect(() => {
    const mine = newest, which = filter;
    attempt;
    let live = true;
    rows = null;
    (async () => {
      // Anime: what's popular, the best of it, and its films. The film database can't narrow its
      // trending lists, so popularity stands in.
      const base = which === "anime" ? [
        ["Popular anime", () => animeList("tv", "&sort_by=popularity.desc")],
        ["Top rated anime", () => animeList("tv", "&sort_by=vote_average.desc&vote_count.gte=300")],
        ["Anime films", () => animeList("movie", "&sort_by=popularity.desc&vote_count.gte=50")],
      ] : which === "movie" ? [
        ["Trending films", "trending/movie/week", "movie"],
        ["Popular films", "movie/popular", "movie"],
        ["Top rated films", "movie/top_rated", "movie"],
      ] : which === "tv" ? [
        ["Trending series", "trending/tv/week", "tv"],
        ["Popular series", "tv/popular", "tv"],
        ["Top rated series", "tv/top_rated", "tv"],
      ] : [
        ["Trending this week", "trending/all/week", ""],
        ["Popular films", "movie/popular", "movie"],
        ["Popular series", "tv/popular", "tv"],
        ["Top rated films", "movie/top_rated", "movie"],
        ["Top rated series", "tv/top_rated", "tv"],
      ];
      const lists = await Promise.all(base.map(([, path, kind]) => (typeof path === "function" ? path() : tmdbList(path, kind))));
      const out = base.map(([name], k) => ({ name, items: lists[k] }));
      // Like what's on the NAS: the film database's recommendations for the newest titles here.
      for (const t of mine) {
        const info = await detailsFor(t).catch(() => null);
        if (!info?.id) continue;
        const [kind, id] = info.id.split(":");
        const items = (await tmdbList(`${kind}/${id}/recommendations`, kind)).filter((x) => !have.has(norm(x.title)));
        if (items.length) out.splice(1, 0, { name: `Because you have ${info.title}`, items });
      }
      if (live) {
        rows = out.filter((r) => r.items.length);
        keyless = !rows.length && (await tmdbKey()) === "";
      }
    })();
    return () => (live = false);
  });

  // Browsing by genre: one or more picked, and what's in all of them, films or series or both, as the switch says.
  // The button is in Media's header, by search; the picker is a grid of genres from the bottom.
  const offered = $derived(GENRES.filter((g) => (filter === "movie" ? g.movie : filter === "tv" ? g.tv : filter === "anime" ? g.name !== "Animation" : true)));
  const chosen = $derived(offered.filter((g) => genres.picked.includes(g.name)));
  function pickGenre(name) {
    genres.picked = genres.picked.includes(name) ? genres.picked.filter((n) => n !== name) : [...genres.picked, name];
  }
  let genreRows = $state(null);
  $effect(() => {
    const gs = chosen, which = filter;
    if (!gs.length) { genreRows = null; return; }
    let live = true;
    genreRows = undefined;
    const kinds = which === "all" ? ["movie", "tv"] : which === "anime" ? ["tv", "movie"] : [which];
    // Films and series taking turns, for All.
    const mix = (lists) => {
      const out = [], seen = new Set();
      for (let i = 0; i < Math.max(0, ...lists.map((l) => l.length)); i++) for (const l of lists) if (l[i] && !seen.has(l[i].id)) { seen.add(l[i].id); out.push(l[i]); }
      return out;
    };
    Promise.all([false, true].map((best) => Promise.all(kinds.map((k) => byGenres(k, gs, best, which === "anime"))).then(mix))).then(([popular, best]) => {
      if (live) genreRows = [{ name: "Popular", items: popular }, { name: "Best rated", items: best }].filter((r) => r.items.length);
    });
    return () => (live = false);
  });

  const hero = $derived(rows?.[0]?.items.find((x) => !have.has(norm(x.title))) || rows?.[0]?.items[0]);
  // The trending poster lights the page.
  $effect(() => { if (hero?.poster) setGlow("library", { img: hero.poster }); });
  // A film already here: straight to it, to watch. A series, or anything new: its whole page (a series' episodes
  // here marked Downloaded), and the way to get the rest.
  function open(x) {
    const t = x.kind !== "tv" ? ownedMatch(x, owned) : null;
    if (t) openLayer("media", { title: t, info: x });
    else openTitle(x);
  }
</script>

{#if rows === null}
  <Skeleton kind="posters" />
{:else if !rows.length}
  <div class="empty-note">
    {#if keyless}
      <b>No film database key</b>
      <span>{ui.me?.role === "member" ? "The NAS's owner adds it under NAS, Services." : "Add it under NAS, Services."}</span>
    {:else}
      <b>Couldn't reach the film database</b>
      <span>Check the connection and try again.</span>
      <button class="btn-soft" onclick={again}>Try again</button>
    {/if}
  </div>
{:else}
  {#if hero && !chosen.length}
    <section class="lib-hero" aria-label="Trending">
      <div class="lib-stage">
        <article class="lib-slide" style:--poster={hero.posterLarge ? `url("${hero.posterLarge}")` : "none"} style:--backdrop={hero.backdrop ? `url("${hero.backdrop}")` : "none"}>
          <div class="lib-hero-text">
            <span class="lib-eyebrow">{rows[0].name}</span>
            <h2>{hero.title}</h2>
            <p class="lib-meta">{[hero.anime ? "Anime" : hero.kind === "tv" ? "Series" : "Film", hero.year, hero.rating ? `★ ${hero.rating.toFixed(1)}` : ""].filter(Boolean).join(" · ")}</p>
            <div class="lib-actions">
              <button class="lib-play" onclick={() => open(hero)}>Details</button>
            </div>
          </div>
        </article>
      </div>
    </section>
  {/if}
  {#if !chosen.length && filter !== "anime"}{@render carryOn?.()}{/if}
  {#if genres.open}
    <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
    <div class="dl-scrim" onclick={(ev) => { if (ev.target === ev.currentTarget) genres.open = false; }}>
      <div class="dl-sheet genre-sheet" role="dialog" aria-modal="true" aria-label="Genres">
        <div class="dl-grab" aria-hidden="true"></div>
        <div class="dl-head">
          <div class="dl-head-text"><h2>Genres</h2><p>Pick one, or several for what's in all of them.</p></div>
          <button class="round" aria-label="Close" onclick={() => (genres.open = false)}><Icon name="close" /></button>
        </div>
        <div class="genre-grid">
          {#each offered as g (g.name)}<button aria-pressed={genres.picked.includes(g.name)} onclick={() => pickGenre(g.name)}>{#if genres.picked.includes(g.name)}<Icon name="check" />{/if}{g.name}</button>{/each}
        </div>
        <div class="dl-done-actions">
          <button class="lib-play" onclick={() => (genres.open = false)}>{chosen.length ? `Show ${chosen.map((g) => g.name).join(" + ")}` : "Done"}</button>
          {#if chosen.length}<button class="lib-info dp-trailer" onclick={() => (genres.picked = [])}>Clear</button>{/if}
        </div>
      </div>
    </div>
  {/if}
  {#if chosen.length}
    <div class="genre-head">
      <h2>{chosen.map((g) => g.name).join(" + ")}</h2>
      <button class="btn-soft" onclick={() => (genres.picked = [])}>Clear</button>
    </div>
    {#if genreRows === undefined}
      <div class="loading"><div class="spinner" role="status" aria-label="Loading"></div></div>
    {:else if !genreRows?.length}
      <p class="tp-hint genre-none">Nothing that's {chosen.map((g) => g.name).join(" and ")}{filter === "all" ? "" : filter === "movie" ? " among films" : filter === "anime" ? " among anime" : " among series"}. Try fewer genres.</p>
    {:else}
      {#each genreRows as row (row.name)}{@render rail(row)}{/each}
    {/if}
  {:else}
  {#if listed.length}{@render rail({ name: "My List", items: listed })}{/if}
  {#each rows as row (row.name)}{@render rail(row)}{/each}
  {/if}
  <p class="tp-credit">Details and images from TMDB.</p>
{/if}

<!-- A row of titles: its name, and posters along it, marked when they're on the NAS -->
{#snippet rail(row)}
  <h2 class="lib-row-title">{row.name}</h2>
  <div class="lib-rail">
    {#each row.items as x (x.id)}
      <button class="poster title-card" onclick={() => open(x)}>
        <span class="poster-img">
          <img src={x.poster} alt="" loading="lazy" />
          {#if have.has(norm(x.title))}<span class="have-mark" title="On your NAS" aria-label="On your NAS"><Icon name="check" /></span>{/if}
        </span>
        <span class="poster-title">{x.title}</span>
        <span class="poster-meta">{[x.year, x.rating ? `★ ${x.rating.toFixed(1)}` : ""].filter(Boolean).join(" · ")}</span>
      </button>
    {/each}
  </div>
{/snippet}
