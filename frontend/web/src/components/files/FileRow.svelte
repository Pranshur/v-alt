<script>
  import Icon from "../common/Icon.svelte";
  import Thumb from "./Thumb.svelte";
  import Check from "../common/Check.svelte";
  import ShareMarks from "../shared/ShareMarks.svelte";
  import { bytes, listURL, prefetch, when } from "../../helpers/state.svelte.js";
  import { itemMenu, openEntry } from "../../helpers/state.svelte.js";
  import { beginSelect, isSelecting, pressHandlers, selection } from "../../helpers/state.svelte.js";

  let { entry, media = [], meta = null } = $props();
  const GLYPHS = { dir: "folder", audio: "audio", video: "video", image: "image", pdf: "pdf", text: "text" };
  const selecting = $derived(isSelecting());
  const on = $derived(selection.has(entry.path));

  const open = () => openEntry(entry, media);
  // svelte-ignore state_referenced_locally
  const press = pressHandlers(entry, open);
</script>

<div class="row" class:on data-path={entry.path}>
  <button class="row-open" {...press} aria-pressed={selecting ? on : undefined}
    onpointerenter={() => entry.dir && prefetch(listURL(entry.path))}>
    {#if selecting}<Check {on} />{/if}
    <Thumb {entry} glyph={GLYPHS[entry.kind] || "file"} />
    <span class="row-text">
      <span class="row-name">{#if entry.star}<span class="star-mark" aria-label="Starred"><Icon name="star-on" /></span>{/if}<ShareMarks path={entry.path} />{entry.name}</span>
      <span class="row-meta">{meta ?? (entry.dir ? `${entry.count || 0} ${entry.count === 1 ? "item" : "items"}` : `${bytes(entry.size)} · ${when(entry.mtime)}`)}</span>
    </span>
  </button>
  {#if !selecting}
    <button class="pick" aria-label="Select {entry.name}" onclick={() => beginSelect(entry)}><Check on={false} /></button>
    <button class="more" aria-label="Options for {entry.name}" onclick={() => itemMenu(entry)}><Icon name="more" /></button>
  {/if}
</div>
