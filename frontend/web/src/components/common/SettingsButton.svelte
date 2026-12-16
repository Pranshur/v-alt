<script>
  // You, at the top right of every tab: a white circle with your initial (a person for the owner), the way to Settings.
  import Icon from "./Icon.svelte";
  import { navigate, ui } from "../../helpers/state.svelte.js";
  let { cls = "" } = $props();
  const initial = $derived((ui.me?.name || "").trim().charAt(0).toUpperCase());
</script>

<button class="square settings-btn me {cls}" aria-label="Settings" onclick={() => navigate("#/settings")}>{#if initial}{initial}{:else}<Icon name="person" />{/if}</button>
