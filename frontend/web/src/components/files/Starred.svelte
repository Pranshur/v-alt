<script>
  import Skeleton from "../common/Skeleton.svelte";
  import Icon from "../common/Icon.svelte";
  import Empty from "../common/Empty.svelte";
  import FileRow from "./FileRow.svelte";
  import { load, parentOf, ui } from "../../helpers/data.svelte.js";
  import { goBack } from "../../helpers/router.svelte.js";
  import { setOrder } from "../../helpers/select.svelte.js";

  let entries = $state(null);
  const media = $derived((entries || []).filter((e) => e.kind === "image" || e.kind === "video" || e.kind === "audio"));
  $effect(() => { if (entries) setOrder(entries); });
  const refresh = () => load("api/stars", (d) => (entries = d.entries)).catch(() => {});
  let last = ui.version;
  $effect(() => { if (ui.version !== last) { last = ui.version; refresh(); } });
  refresh();
</script>

<header class="top">
  <button class="square" aria-label="Back" onclick={goBack}><Icon name="back" /></button>
  <div class="top-title"><h1>Starred</h1><span class="readout">{#if entries}{entries.length} {entries.length === 1 ? "item" : "items"}{/if}</span></div>
</header>
{#if entries && !entries.length}
  <Empty glyph="star" title="Nothing starred yet" text="Star files and folders from their menu to keep them here." />
{:else if entries}
  {#each entries as e (e.path)}
    <div style:height="62px"><FileRow entry={e} {media} meta={parentOf(e.path) || "Files"} /></div>
  {/each}
{:else}
  <Skeleton kind="rows" />
{/if}
