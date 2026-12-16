<script>
  // A file's or folder's copies on the backup: the latest, and older ones a nightly copy replaced, each restorable.
  // A restore never overwrites what's on the NAS: if something is there, the copy comes back beside it.
  import Icon from "../common/Icon.svelte";
  import { bytes, changed, get, leaving } from "../../helpers/state.svelte.js";
  import { restore as restoreFrom } from "../../helpers/state.svelte.js";
  import { closeLayer, folderHash, navigate } from "../../helpers/state.svelte.js";

  let { entry } = $props();
  let data = $state(null);
  let busy = $state(""); // the version being restored
  let progress = $state(0);
  let problem = $state("");
  let restored = $state(""); // where it came back
  // svelte-ignore state_referenced_locally
  get(`api/backup/versions?path=${encodeURIComponent(entry.path)}`).then((d) => (data = d)).catch(() => (data = { available: false, error: "The backup couldn't be read." }));

  const when = (sec) => new Date(sec * 1000).toLocaleString(undefined, { day: "numeric", month: "short", hour: "numeric", minute: "2-digit" });
  const parentOf = (p) => (p.includes("/") ? p.slice(0, p.lastIndexOf("/")) : "");

  const left = leaving();
  async function restore(v) {
    busy = v.id || "latest";
    problem = "";
    progress = 0;
    try {
      ({ dest: restored } = await restoreFrom({ path: entry.path, version: v.id }, { onProgress: (p) => (progress = p), signal: left }));
      changed();
    } catch (err) { if (err?.name !== "AbortError") problem = err.message || "The restore didn't work."; }
    busy = "";
  }
</script>

<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
<div class="scrim dash-scrim" onclick={(ev) => { if (ev.target === ev.currentTarget && !busy) closeLayer(); }}>
  <div class="dash-sheet" role="dialog" aria-modal="true" aria-label="Previous versions">
    <div class="nd-head">
      <span class="nd-icon"><Icon name="restore" /></span>
      <div class="nd-title"><b>Previous versions</b><span>{entry.name}</span></div>
      <button class="round" aria-label="Close" disabled={!!busy} onclick={() => closeLayer()}><Icon name="close" /></button>
    </div>

    {#if !data}
      <div class="loading small"><div class="spinner" role="status" aria-label="Loading"></div></div>
    {:else if restored}
      <div class="nf-center nf-step">
        <span class="nf-done"><Icon name="check" /></span>
        <h3>Restored</h3>
        <p class="nf-lede">{restored === entry.path ? `${entry.name} is back where it was.` : `It's back beside the current one, as “${restored.slice(restored.lastIndexOf("/") + 1)}”.`}</p>
        <button class="nf-primary" onclick={() => { closeLayer(); navigate(folderHash(parentOf(restored))); }}>Show in Files</button>
      </div>
    {:else if !data.available}
      <p class="nd-note">{data.error || "No backup drive is connected."} Set one up from the NAS page.</p>
    {:else if data.leftOut}
      <p class="nd-note">{data.leftOut}</p>
    {:else if !data.versions?.length}
      <p class="nd-note">There's no copy of this on the backup yet. New files are copied tonight, or now with Back up now on the NAS page.</p>
    {:else}
      {#if problem}<p class="nd-note" role="alert">{problem}</p>{/if}
      <div class="nd-group">
        {#each data.versions as v, i (v.id)}
          <button class="sheet-btn vs-row" disabled={!!busy} onclick={() => restore(v)}>
            <Icon name={v.dir ? "folder" : "file"} />
            <span class="bp-name">
              <span>{v.id ? `From ${when(v.at)}` : "Latest backup"}</span>
              <small>{v.id ? "Replaced or deleted that night" : `Copied ${when(v.at)}`}{v.dir ? "" : ` · ${bytes(v.size)}`}</small>
            </span>
            {#if busy === (v.id || "latest")}<span class="vs-progress">{Math.round(progress * 100)}%</span>{:else}<span class="vs-action">Restore</span>{/if}
          </button>
        {/each}
      </div>
      <p class="nd-foot">{data.onNAS ? "Restoring brings a copy back beside the current one. Nothing on the NAS is overwritten." : "It's not on the NAS now, so it comes back where it was."} Older versions are kept for a month.</p>
    {/if}
  </div>
</div>
