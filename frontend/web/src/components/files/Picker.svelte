<script>
  // Choose where something goes. Folders are browsed here without leaving the page you were on.
  import Icon from "../common/Icon.svelte";
  import { baseOf, failed, listURL, load, parentOf } from "../../helpers/state.svelte.js";
  import { copyMany, moveMany } from "../../helpers/state.svelte.js";
  import { closeLayer } from "../../helpers/state.svelte.js";
  import { sorted } from "../../helpers/state.svelte.js";

  let { entries, mode = "move", then, onPick = null } = $props(); // onPick(dest): a move of its own (out of Private)
  let path = $state("");
  let folders = $state(null);
  let busy = $state(false);
  // svelte-ignore state_referenced_locally
  const picked = new Set(entries.map((e) => e.path));
  // svelte-ignore state_referenced_locally
  const verb = mode === "copy" ? "Copy" : "Move";

  async function open(p) {
    path = p;
    folders = null;
    try {
      await load(listURL(p), (d) => { if (path === p) folders = sorted(d.entries.filter((e) => e.dir && !picked.has(e.path))); });
    } catch (err) { failed(err); }
  }
  // svelte-ignore state_referenced_locally
  open("");

  async function go() {
    busy = true;
    // Closing destroys this panel, so everything it needs is read first.
    const dest = path, list = entries, after = then, copy = mode === "copy", own = onPick;
    await closeLayer();
    try { await (own ? own(dest) : (copy ? copyMany : moveMany)(list, dest)); await after?.(); } catch (err) { failed(err); }
  }
</script>

<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
<div class="scrim" onclick={(ev) => { if (ev.target === ev.currentTarget) closeLayer(); }}>
  <div class="sheet picker" role="dialog" aria-modal="true" aria-label="Choose a folder">
    <div class="picker-head">
      {#if path}<button class="square" aria-label="Up one folder" onclick={() => open(parentOf(path))}><Icon name="back" /></button>{/if}
      <div class="picker-title">
        <span class="micro">{verb} {entries.length} {entries.length === 1 ? "item" : "items"} to</span>
        <b>{path ? baseOf(path) : "Files"}</b>
      </div>
    </div>
    <div class="picker-list">
      {#if folders && !folders.length}
        <p class="micro picker-none">No folders here</p>
      {:else if folders}
        {#each folders as f (f.path)}
          <button class="sheet-btn" onclick={() => open(f.path)}><Icon name="folder" /><span class="grow-name">{f.name}</span><span class="chev"><Icon name="next" /></span></button>
        {/each}
      {:else}
        <div class="loading small"><div class="spinner" role="status" aria-label="Loading"></div></div>
      {/if}
    </div>
    <div class="dialog-actions picker-actions">
      <button class="pill" onclick={() => closeLayer()}>Cancel</button>
      <button class="pill primary" disabled={busy} onclick={go}>{verb} here</button>
    </div>
  </div>
</div>
