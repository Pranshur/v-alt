<script>
  import { onMount } from "svelte";
  import Icon from "../common/Icon.svelte";
  import Empty from "../common/Empty.svelte";
  import FileRow from "./FileRow.svelte";
  import { failed, parentOf, q, load } from "../../helpers/data.svelte.js";
  import { goBack, route } from "../../helpers/router.svelte.js";
  import { setOrder } from "../../helpers/select.svelte.js";

  let term = $state(route.query);
  let results = $state(null);
  let input = $state();
  let timer;
  const media = $derived((results || []).filter((e) => e.kind === "image" || e.kind === "video" || e.kind === "audio"));

  $effect(() => { setOrder(results || []); });

  async function run() {
    const t = term.trim();
    history.replaceState(history.state, "", "#/search/" + q(t));
    if (!t) { results = null; return; }
    try {
      await load(`api/search?q=${q(t)}`, (d) => { if (term.trim() === t) results = d.entries; });
    } catch (err) { failed(err); }
  }
  onMount(() => { input?.focus(); if (term) run(); });
</script>

<header class="top">
  <button class="square" aria-label="Back" onclick={goBack}><Icon name="back" /></button>
  <div class="top-title"><h1>Search</h1></div>
</header>
<div class="searchbar">
  <Icon name="search" />
  <input bind:this={input} bind:value={term} type="search" placeholder="Search" aria-label="Search" autocomplete="off" enterkeyhint="search"
    oninput={() => { clearTimeout(timer); timer = setTimeout(run, 240); }} />
</div>
<!-- Before anything is typed: kinds of file, one tap each, as in Apple's Files -->
{#if !term.trim()}
  <p class="search-suggest-label">Suggested</p>
  <div class="search-suggest">
    {#each [["pdf", "PDFs", "pdf"], ["photos", "Photos", "image"], ["videos", "Videos", "video"], ["music", "Music", "audio"], ["documents", "Documents", "text"]] as [q, label, icon] (q)}
      <button onclick={() => { term = q; run(); }}><Icon name={icon} />{label}</button>
    {/each}
  </div>
{:else if results && !results.length}
  <Empty glyph="search" title="Nothing found" text={`Nothing matches "${term.trim()}".`} />
{:else if results}
  {#each results as e (e.path)}
    <div style:height="64px"><FileRow entry={e} {media} meta={parentOf(e.path) || "Files"} /></div>
  {/each}
{/if}
