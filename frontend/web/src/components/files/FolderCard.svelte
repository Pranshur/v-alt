<script>
  import Icon from "../common/Icon.svelte";
  import { folderHue } from "../../helpers/logic.js";
  import Check from "../common/Check.svelte";
  import ShareMarks from "../shared/ShareMarks.svelte";
  import { listURL, prefetch, thumbURL } from "../../helpers/state.svelte.js";
  import { itemMenu, openEntry } from "../../helpers/state.svelte.js";
  import { isSelecting, pressHandlers, selection } from "../../helpers/state.svelte.js";

  let { entry, special = null, tall = false } = $props();
  const on = $derived(selection.has(entry.path));
  const selecting = $derived(isSelecting());
  const covers = $derived(entry.covers || []);
  let pick = $state(0);
  const hue = $derived(entry.starredCard ? 45 : folderHue(entry.name));
  // svelte-ignore state_referenced_locally
  const press = special ? { onclick: special } : pressHandlers(entry, () => openEntry(entry));
</script>

<div class="fcard" class:on class:tall data-path={entry.path}>
  <button class="fcard-open" aria-label={entry.name} aria-pressed={selecting ? on : undefined} {...press} onpointerenter={() => !special && prefetch(listURL(entry.path))}>
    <!-- One key photo, with the album's other photos as edges stacked behind it; a photo that fails gives way to the next. -->
    <span class="cover" class:stack={covers.length > 1}>
      <span class="mosaic">
        {#if covers[pick]}
          {#key covers[pick]}<img src={thumbURL(covers[pick], entry.mtime)} alt="" loading="lazy" decoding="async" onerror={() => pick++} />{/key}
        {:else}<span class="fglyph" style:--hue={hue}><Icon name={entry.starredCard ? "star" : "folder"} /></span>{/if}
      </span>
    </span>
    <span class="fcard-text">
      <span class="fcard-name">{#if entry.star || entry.starredCard}<span class="star-mark"><Icon name="star-on" /></span>{/if}<ShareMarks path={entry.path} />{entry.name}</span>
      <span class="fcard-meta">{entry.count || 0} {entry.count === 1 ? "item" : "items"}</span>
    </span>
    
  </button>
  {#if selecting && !special}
    <span class="tile-check"><Check {on} /></span>
  {:else if !special}
    <button class="fcard-more" aria-label="Options for {entry.name}" onclick={() => itemMenu(entry)}><Icon name="more" /></button>
  {/if}
</div>
