<script>
  // What's using space. Bars are one colour: they show amount, and the label says what it is.
  import Icon from "../common/Icon.svelte";
  import FileRow from "../files/FileRow.svelte";
  import { baseOf, bytes, failed, load, parentOf, ui } from "../../helpers/data.svelte.js";
  import { folderHash, goBack, navigate } from "../../helpers/router.svelte.js";

  let data = $state(null);
  let dups = $state(null);
  let scanning = $state(false);
  const LABELS = { photos: "Photos", videos: "Videos", audio: "Audio", documents: "Documents", other: "Other" };
  const used = $derived(data ? data.total - data.free : 0);
  const peak = $derived(data ? Math.max(...data.kinds.map((k) => k.bytes), 1) : 1);
  const refresh = () => load("api/insights", (d) => (data = d)).catch(failed);
  let last = ui.version;
  $effect(() => { if (ui.version !== last) { last = ui.version; refresh(); if (dups) findDups(); } });
  refresh();

  async function findDups() {
    scanning = true;
    try { await load("api/duplicates", (d) => (dups = d)); } catch (err) { failed(err); }
    scanning = false;
  }
</script>

<header class="top">
  <button class="square" aria-label="Back" onclick={goBack}><Icon name="back" /></button>
  <div class="top-title"><h1>Storage</h1><span class="readout">{#if data}{bytes(used)} used of {bytes(data.total)}{/if}</span></div>
</header>

{#if data}
  <div class="hairmeter in-card" role="img" aria-label="{((used / data.total) * 100).toFixed(1)}% used"><i style:width="{Math.max((used / data.total) * 100, 0.6)}%"></i></div>

  <div class="section-head page-head"><span>By type</span><i></i></div>
  <div class="kinds">
    {#each data.kinds as k (k.kind)}
      <div class="kind-row">
        <span class="kind-name">{LABELS[k.kind]}</span>
        <span class="kind-bar"><i style:width="{(k.bytes / peak) * 100}%"></i></span>
        <span class="kind-val">{bytes(k.bytes)}<small>{k.count}</small></span>
      </div>
    {/each}
    <div class="kind-row quiet">
      <span class="kind-name">In Trash</span><span class="kind-bar"></span>
      <span class="kind-val">{bytes(data.trash)}{#if data.trash}<button class="btn-soft small" onclick={() => navigate("#/trash")}>Open</button>{/if}</span>
    </div>
    <div class="kind-row quiet">
      <span class="kind-name">Previews</span><span class="kind-bar"></span><span class="kind-val">{bytes(data.cache)}</span>
    </div>
  </div>

  <div class="section-head page-head"><span>Largest folders</span><i></i></div>
  {#each data.folders as f (f.path)}
    <div class="row" style:height="56px">
      <button class="row-open" onclick={() => navigate(folderHash(f.path))}>
        <span class="row-thumb"><Icon name="folder" /></span>
        <span class="row-text"><span class="row-name">{baseOf(f.path)}</span><span class="row-meta">{bytes(f.bytes)} · {parentOf(f.path) || "Files"}</span></span>
      </button>
    </div>
  {/each}

  <div class="section-head page-head"><span>Largest files</span><i></i></div>
  {#each data.largest as e (e.path)}
    <div style:height="62px"><FileRow entry={e} meta="{bytes(e.size)} · {parentOf(e.path) || 'Files'}" /></div>
  {/each}

  <div class="section-head page-head"><span>Duplicates</span><i></i></div>
  {#if dups}
    <p class="readout dup-sum">{dups.groups.length ? `${dups.groups.length} ${dups.groups.length === 1 ? "set" : "sets"} of identical files · ${bytes(dups.wasted)} could be freed` : "No identical files found"}</p>
    {#each dups.groups as g, gi (gi)}
      <div class="dup-group">
        {#each g.files as e (e.path)}<div style:height="62px"><FileRow entry={e} meta="{bytes(e.size)} · {parentOf(e.path) || 'Files'}" /></div>{/each}
      </div>
    {/each}
  {:else}
    <p class="readout dup-sum">Compares file contents, not names. The first scan reads every file that might match, so it can take a while.</p>
    <button class="pill" disabled={scanning} onclick={findDups}>{scanning ? "Scanning…" : "Find duplicates"}</button>
  {/if}
{:else}
  <div class="loading"><div class="spinner" role="status" aria-label="Loading"></div></div>
{/if}
