<script>
  // The badges on something shared with people, or out as a live link.
  import Icon from "../common/Icon.svelte";
  import { marks } from "../../helpers/state.svelte.js";

  let { path } = $props();
</script>

{#if marks.people.has(path)}<span class="share-mark" aria-label="Shared with people" title="Shared with people"><Icon name="users" /></span>{/if}{#if marks.links.has(path)}<span class="share-mark" aria-label="Has a live link" title="Has a live link"><Icon name="link" /></span>{/if}