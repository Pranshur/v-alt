<script>
  import Icon from "./Icon.svelte";
  let { glyph, title, text = "", children = undefined } = $props();
</script>

<div class="empty">
  <div class="glyph"><Icon name={glyph} /></div>
  <b>{title}</b>{text}
  {#if children}<div style:margin-top="16px">{@render children()}</div>{/if}
</div>
