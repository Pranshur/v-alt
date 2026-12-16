<script>
  // The way to Settings: the same gear at the top right of every tab, so it's always where you last saw it.
  import Icon from "./Icon.svelte";
  import { navigate } from "../../helpers/state.svelte.js";
  let { cls = "square" } = $props(); // the tab's own round-button look
</script>

<button class="{cls} settings-btn" aria-label="Settings" onclick={() => navigate("#/settings")}><Icon name="gear" /></button>
