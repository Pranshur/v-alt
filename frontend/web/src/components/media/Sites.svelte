<script>
  // Choose the sites torrent search covers, from the catalogue on the NAS, and what each is for: films and series,
  // anime, or both. V-alt adds none on its own. A page of Media settings (#/mediasettings/sites), also at #/sites.
  import Icon from "../common/Icon.svelte";
  import Empty from "../common/Empty.svelte";
  import { get, post, toast } from "../../helpers/state.svelte.js";
  import { askConfirm } from "../../helpers/state.svelte.js";
  import { goBack, openLayer } from "../../helpers/state.svelte.js";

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

<header class="top">
  <button class="square" aria-label="Back" onclick={goBack}><Icon name="back" /></button>
  <div class="top-title"><h1 class="sites-title">Sites</h1></div>
</header>

{#if problem && !all}
  <Empty glyph="info" title="Can't load the sites" text={problem} />
{:else if all}
  {#each groups as [k, name, list] (k)}
    {#if list.length || k === "general"}
      <div class="ms-sec site-sec">{name.replace("For films", "Films").replace("For anime", "Anime")}</div>
      <div class="ms-grp">
        {#each list as site (site.id)}
          <div class="ms-r site-r">
            <button class="ms-t site-open" onclick={() => add(site)}><span class="ms-nm row-name">{site.name}</span><span class="ms-sub site-meta">{LABEL[site.type] || site.type}{site.use === "both" ? ` · ${USE.both}` : ""}</span></button>
            <button class="site-x" aria-label="Remove {site.name}" onclick={() => remove(site)}><Icon name="close" /></button>
          </div>
        {:else}
          <div class="ms-r"><span class="ms-t"><span class="ms-sub">None yet. Search covers every site you add.</span></span></div>
        {/each}
      </div>
    {/if}
  {/each}

  <div class="ms-sec">Add a site</div>
  <div class="searchbar">
    <Icon name="search" />
    <input bind:value={filter} type="search" placeholder="Find a site" aria-label="Find a site by name" autocomplete="off" />
  </div>
  {#if !filter.trim()}
    <div class="seg wide site-seg" role="tablist" aria-label="Kind of site">
      {#each TYPES as [k, label] (k)}<button role="tab" aria-selected={type === k} onclick={() => (type = k)}>{label}</button>{/each}
    </div>
  {/if}
  <div class="ms-grp">
    {#each shown as site (site.id)}
      <button class="ms-r site-hit" onclick={() => add(site)}>
        <span class="ms-t"><span class="ms-nm site-name">{site.name}{#if site.language}<small> · {site.language}</small>{/if}</span><span class="ms-sub">{site.description}</span></span>
        <span class="site-add">Add</span>
      </button>
    {:else}
      <div class="ms-r"><span class="ms-t"><span class="ms-sub">No sites match.</span></span></div>
    {/each}
  </div>
  {#if !filter.trim() && type !== "public"}<p class="ms-foot">{type === "private" ? "Private sites need your own account." : "Semi-private sites usually need an account."}</p>{/if}
{:else}
  <div class="loading"><div class="spinner" role="status" aria-label="Loading"></div></div>
{/if}

<style>
  .site-r { padding-right: 6px; }
  .site-r .ms-t { text-align: left; color: var(--text); }
  .site-x { flex: none; width: 36px; height: 36px; display: grid; place-items: center; color: var(--faint); }
  .site-x :global(svg) { width: 16px; height: 16px; }
  .site-seg { width: auto; margin: 10px var(--gutter); }
  .site-add { flex: none; font-size: 14px; color: var(--blue); }
  .searchbar { margin: 0 var(--gutter); }
</style>
