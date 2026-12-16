<script>
  // Choose the sites torrent search covers, from the catalogue on the NAS, and what each is for: films and series,
  // anime, or both. V-alt adds none on its own. Shown as a section of Media settings (embedded), or on its own.
  import Icon from "../common/Icon.svelte";
  import Empty from "../common/Empty.svelte";
  import { get, post, toast } from "../../helpers/state.svelte.js";
  import { askConfirm } from "../../helpers/state.svelte.js";
  import { goBack, openLayer } from "../../helpers/state.svelte.js";

  let { embedded = false } = $props();
  let all = $state(null);
  let problem = $state(null);
  let filter = $state("");
  let type = $state("public");
  const TYPES = [["public", "Public"], ["semi-private", "Semi-private"], ["private", "Private"]];

  let uses = $state({});
  async function refresh() {
    try {
      const [d, chosen] = await Promise.all([get("api/sites/catalog"), get("api/sites").catch(() => ({}))]);
      uses = Object.fromEntries((chosen.sites || []).map((x) => [x.id, x.use]));
      all = d.sites;
    } catch (err) { problem = err.message || "Can't reach the NAS."; }
  }
  refresh();

  const mine = $derived((all || []).filter((x) => x.configured).map((x) => ({ ...x, use: uses[x.id] || (/\banime\b/i.test(x.description || "") ? "anime" : "general") })));
  // Your sites, by what they're searched for; one used for both is under each.
  const groups = $derived([["general", "For films & series"], ["anime", "For anime"]].map(([k, name]) => [k, name, mine.filter((x) => x.use === k || x.use === "both")]));
  const USE = { general: "Films & series", anime: "Anime", both: "Films, series & anime" };
  const shown = $derived.by(() => {
    const f = filter.trim().toLowerCase();
    return (all || []).filter((x) => !x.configured && (f ? x.name.toLowerCase().includes(f) || x.id.includes(f) : x.type === type));
  });

  const add = (site) => openLayer("siteform", { site, done: refresh });
  const remove = (site) => askConfirm({
    title: `Stop searching ${site.name}?`, text: "It's removed from your sites. You can add it again any time.", action: "Remove",
    run: async () => { await post("api/sites/remove", { id: site.id }); toast(`${site.name} removed`); await refresh(); },
  });
  const LABEL = { public: "Public", "semi-private": "Semi-private", private: "Private" };
</script>

{#if embedded}
  <h2 class="lib-row-title sites-title">Sites{#if all}<span>{mine.length} chosen · {all.length} available</span>{/if}</h2>
{:else}
<header class="top">
  <button class="square" aria-label="Back" onclick={goBack}><Icon name="back" /></button>
  <div class="top-title"><h1>Sites</h1><span class="readout">{#if all}{mine.length} chosen · {all.length} available{/if}</span></div>
</header>
{/if}

{#if problem && !all}
  <Empty glyph="info" title="Can't load the sites" text={problem} />
{:else if all}
  {#if !mine.length}
    <div class="section-head page-head" class:sub-head={embedded}><span>Your sites</span><b>0</b><i></i></div>
    <p class="readout src-intro" class:wrap-intro={embedded}>None yet. Add sites below, and search covers all of them at once.</p>
  {/if}
  {#each mine.length ? groups : [] as [k, name, list] (k)}
    <div class="section-head page-head" class:sub-head={embedded}><span>{name}</span><b>{list.length}</b><i></i></div>
    {#if !list.length}<p class="readout src-intro" class:wrap-intro={embedded}>{k === "anime" ? "None yet, so anime is searched on all your sites. Add an anime site below, or set one of yours to anime." : "None yet, so films and series are searched on all your sites."}</p>{/if}
    {#each list as site (site.id)}
      <div class="row" style:height="60px">
        <button class="row-open" onclick={() => add(site)}>
          <span class="row-thumb chosen"><Icon name="check" /></span>
          <span class="row-text"><span class="row-name">{site.name}</span><span class="row-meta">{LABEL[site.type] || site.type} · {USE[site.use]}</span></span>
        </button>
        <button class="more" aria-label="Remove {site.name}" onclick={() => remove(site)}><Icon name="trash" /></button>
      </div>
    {/each}
  {/each}

  <div class="section-head page-head" class:sub-head={embedded}><span>Add a site</span><i></i></div>
  <div class="searchbar">
    <Icon name="search" />
    <input bind:value={filter} type="search" placeholder="Find a site by name" aria-label="Find a site by name" autocomplete="off" />
  </div>
  {#if !filter.trim()}
    <div class="shelves" role="tablist" aria-label="Kind of site">
      {#each TYPES as [k, label] (k)}<button role="tab" aria-selected={type === k} onclick={() => (type = k)}>{label}</button>{/each}
    </div>
    {#if type !== "public"}<p class="readout src-intro" class:wrap-intro={embedded}>{type === "private" ? "Private sites need your own account on them." : "Semi-private sites usually need an account."}</p>{/if}
  {/if}
  {#each shown as site (site.id)}
    <button class="hit" onclick={() => add(site)}>
      <span class="hit-title">{site.name}{#if site.language}<small>{site.language}</small>{/if}</span>
      <span class="hit-raw wrap">{site.description}</span>
    </button>
  {/each}
  {#if !shown.length}<p class="readout src-intro" class:wrap-intro={embedded}>No sites match.</p>{/if}
{:else}
  <div class="loading"><div class="spinner" role="status" aria-label="Loading"></div></div>
{/if}

<style>
  .sites-title { margin: 22px 4px 4px; display: flex; align-items: baseline; gap: 10px; }
  .sub-head { font-size: 17px; padding-top: 6px; }
  .wrap-intro { white-space: normal; overflow: visible; text-overflow: clip; line-height: 1.4; }
  .sites-title span { font-size: 14px; font-weight: 400; letter-spacing: 0; color: var(--dim); }
</style>
