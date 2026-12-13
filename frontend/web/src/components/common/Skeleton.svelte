<script>
  // While a page loads, its shape in soft grey with a slow shimmer, as Apple's apps do, rather than a spinner on an
  // empty page: posters, rows of a list, folder cards or the home's tiles.
  let { kind = "rows", count = kind === "posters" ? 9 : kind === "tiles" ? 6 : kind === "cards" ? 4 : 6 } = $props();
</script>

<div class="sk sk-{kind}" role="status" aria-label="Loading">
  {#each Array(count) as _, i (i)}
    {#if kind === "posters"}
      <div class="sk-poster"><div class="sk-block"></div><div class="sk-line" style:width="{70 - (i % 3) * 12}%"></div></div>
    {:else if kind === "cards"}
      <div class="sk-card"><div class="sk-block"></div><div class="sk-line" style:width="{60 - (i % 2) * 15}%"></div></div>
    {:else if kind === "tiles"}
      <div class="sk-block sk-tile"></div>
    {:else}
      <div class="sk-row"><div class="sk-dot"></div><div class="sk-lines"><div class="sk-line" style:width="{72 - (i % 3) * 14}%"></div><div class="sk-line short"></div></div></div>
    {/if}
  {/each}
</div>
