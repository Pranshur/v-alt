<script>
  import Icon from "../common/Icon.svelte";
  import Check from "../common/Check.svelte";
  import { marks } from "../../helpers/state.svelte.js";
  import { canThumb, thumbURL } from "../../helpers/state.svelte.js";
  import { itemMenu, openEntry } from "../../helpers/state.svelte.js";
  import { beginSelect, isSelecting, pressHandlers, selection } from "../../helpers/state.svelte.js";

  let { entry, media = [] } = $props();
  let broken = $state(false);
  let ready = $state(false);
  const on = $derived(selection.has(entry.path));
  const selecting = $derived(isSelecting());
  const isMedia = $derived(entry.kind === "image" || entry.kind === "video");
  const ext = $derived((entry.name.includes(".") ? entry.name.slice(entry.name.lastIndexOf(".") + 1) : "file").slice(0, 5));
  // svelte-ignore state_referenced_locally
  const press = pressHandlers(entry, () => openEntry(entry, media));
</script>

<div class="tile-wrap" data-path={entry.path}>
  <button class="tile" class:on class:loaded={ready || broken || !canThumb(entry.name)} aria-label={entry.name} aria-pressed={selecting ? on : undefined} {...press}>
    {#if canThumb(entry.name) && !broken}
      <img src={thumbURL(entry.path, entry.mtime)} alt="" loading="lazy" decoding="async" class:ready onload={() => (ready = true)} onerror={() => (broken = true)} />
      {#if entry.kind === "video"}<span class="tile-play"><Icon name="play" /></span>{/if}
    {:else if isMedia}
      <span class="tile-mark"><Icon name={entry.kind === "video" ? "play" : "image"} /></span>
      <span class="tile-name">{entry.name}</span>
    {:else}
      <span class="tile-ext">{ext}</span>
      <span class="tile-name">{entry.name}</span>
    {/if}
    {#if entry.star}<span class="tile-star" aria-label="Starred"><Icon name="star-on" /></span>{/if}
    {#if marks.people.has(entry.path) || marks.links.has(entry.path)}<span class="tile-share" aria-label="Shared"><Icon name={marks.people.has(entry.path) ? "users" : "link"} /></span>{/if}
  </button>
  {#if selecting}
    <span class="tile-check"><Check {on} /></span>
  {:else if isMedia}
    <button class="tile-check hoverable" aria-label="Select {entry.name}" onclick={() => beginSelect(entry)}><Check on={false} /></button>
  {:else}
    <button class="tile-more" aria-label="Options for {entry.name}" onclick={() => itemMenu(entry)}><Icon name="more" /></button>
  {/if}
</div>
