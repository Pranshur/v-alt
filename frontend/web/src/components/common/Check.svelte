<script>
  import Icon from "./Icon.svelte";
  let { on } = $props();
</script>

<span class="check" class:on aria-hidden="true">{#if on}<Icon name="check" />{/if}</span>
