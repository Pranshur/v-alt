<script>
  import Icon from "../common/Icon.svelte";
  import { bytes, failed, load, parentOf, q } from "../../helpers/state.svelte.js";
  import { setStar } from "../../helpers/state.svelte.js";
  import { closeLayer } from "../../helpers/state.svelte.js";

  let { entry } = $props();
  let info = $state(null);
  // svelte-ignore state_referenced_locally
  let starred = $state(!!entry.star);
  // svelte-ignore state_referenced_locally
  load(`api/info?path=${q(entry.path)}`, (d) => (info = d)).catch(failed);

  const KINDS = { dir: "Folder", image: "Photo", video: "Video", audio: "Audio", pdf: "PDF", text: "Text", file: "File" };
  const full = (t) => new Date(t * 1000).toLocaleString(undefined, { day: "numeric", month: "short", year: "numeric", hour: "numeric", minute: "2-digit" });
  const taken = (t) => new Date(t * 1000).toLocaleString(undefined, { timeZone: "UTC", day: "numeric", month: "short", year: "numeric", hour: "numeric", minute: "2-digit" });
  const m = $derived(info?.meta);
  async function toggle() { await setStar([entry], !starred); starred = !starred; }
</script>

<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
<div class="scrim" onclick={(ev) => { if (ev.target === ev.currentTarget) closeLayer(); }}>
  <div class="sheet info" role="dialog" aria-modal="true" aria-label="Info for {entry.name}">
    <div class="info-head">
      <div class="info-name">{entry.name}</div>
      <button class="square" class:lit={starred} aria-label={starred ? "Remove star" : "Star"} onclick={toggle}><Icon name={starred ? "star-on" : "star"} /></button>
    </div>
    <dl class="stats">
      <dt>Type</dt><dd>{KINDS[entry.kind] || "File"}</dd>
      {#if info?.bytes != null}
        <dt>Size</dt><dd>{bytes(info.bytes)}</dd>
        <dt>Contains</dt><dd>{info.files} {info.files === 1 ? "file" : "files"}, {info.folders} {info.folders === 1 ? "folder" : "folders"}</dd>
      {:else if !entry.dir}
        <dt>Size</dt><dd>{bytes(entry.size)}</dd>
      {/if}
      <dt>Where</dt><dd class="wrap">{parentOf(entry.path) || "Files"}</dd>
      {#if info?.access}
        <dt>Who has access</dt>
        <dd class="wrap">{info.access.length ? info.access.map((a) => `${a.name}${a.sharedIt ? " (shared it)" : a.private ? " (their space)" : a.readOnly ? " (reader)" : " (editor)"}`).join(", ") : "Only you"}</dd>
      {/if}
      <dt>Modified</dt><dd>{full(entry.mtime)}</dd>
      {#if m?.taken}<dt>Taken</dt><dd>{taken(m.taken)}</dd>{/if}
      {#if m?.w}<dt>Dimensions</dt><dd>{m.w} × {m.h}{m.w * m.h > 1e6 ? ` · ${(m.w * m.h / 1e6).toFixed(1)} MP` : ""}</dd>{/if}
      {#if m?.make || m?.model}<dt>Camera</dt><dd class="wrap">{[m.make, m.model].filter(Boolean).join(" ")}</dd>{/if}
      {#if m?.gps}<dt>Location</dt><dd><a class="link" href="geo:{m.lat.toFixed(6)},{m.lon.toFixed(6)}?q={m.lat.toFixed(6)},{m.lon.toFixed(6)}">{m.lat.toFixed(4)}, {m.lon.toFixed(4)}</a></dd>{/if}
    </dl>
    {#if !info}<div class="loading small"><div class="spinner" role="status" aria-label="Loading"></div></div>{/if}
  </div>
</div>
