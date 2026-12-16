<script>
  import Icon from "../common/Icon.svelte";
  import { canThumb, thumbURL } from "../../helpers/state.svelte.js";
  import { folderHue } from "../../helpers/logic.js";
  let { entry, glyph } = $props();
  let broken = $state(false);
</script>

<span class="row-thumb" class:dir={entry.kind === "dir"} style:--hue={entry.kind === "dir" ? folderHue(entry.name) : null}>
  <Icon name={glyph} />
  {#if entry.kind === "dir" ? entry.cover && !broken : (entry.kind === "image" || entry.kind === "video" || entry.kind === "pdf") && canThumb(entry.name) && !broken}
    <img src={thumbURL(entry.cover || entry.path, entry.mtime)} alt="" loading="lazy" decoding="async" onerror={() => (broken = true)} />
  {/if}
</span>
