<script>
  import { ICONS } from "../../helpers/logic.js";
  let { name } = $props();
</script>

<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">{@html ICONS[name] || ""}</svg>
