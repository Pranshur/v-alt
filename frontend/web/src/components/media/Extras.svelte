<script>
  // Below a title: who's in it, and more like it, each opening the title's page.
  import { openTitle } from "../../helpers/media.svelte.js";

  let { more } = $props();
  const initials = (n) => n.split(/\s+/).map((w) => w[0]).slice(0, 2).join("");
</script>

{#if more?.cast.length}
  <h3 class="lib-row-title">Cast</h3>
  <div class="lib-rail dp-cast">
    {#each more.cast as c (c.name + c.role)}
      <div class="dp-person">
        <span class="dp-face" style:background-image={c.photo ? `url("${c.photo}")` : undefined}>{c.photo ? "" : initials(c.name)}</span>
        <b>{c.name}</b>{#if c.role}<small>{c.role}</small>{/if}
      </div>
    {/each}
  </div>
{/if}
{#if more?.similar.length}
  <h3 class="lib-row-title">More like this</h3>
  <div class="lib-rail">
    {#each more.similar as x (x.id)}
      <button class="poster title-card" onclick={() => openTitle(x)}>
        <span class="poster-img"><img src={x.poster} alt="" loading="lazy" /></span>
        <span class="poster-title">{x.title}</span>
        <span class="poster-meta">{[x.year, x.rating ? `★ ${x.rating.toFixed(1)}` : ""].filter(Boolean).join(" · ")}</span>
      </button>
    {/each}
  </div>
{/if}
