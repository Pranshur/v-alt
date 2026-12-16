<script>
  // A site's settings, as the catalogue describes them. Public sites usually need nothing: just Add.
  import { failed, get, post, toast } from "../../helpers/state.svelte.js";
  import { closeLayer } from "../../helpers/state.svelte.js";

  let { site, done } = $props();
  // What it's searched for: anime sites for anime, others for films and series, until changed here.
  // svelte-ignore state_referenced_locally
  let use = $state(site.use || (/\banime\b/i.test(site.description || "") ? "anime" : "general"));
  let fields = $state(null);
  let values = $state({});
  let busy = $state(false);
  // svelte-ignore state_referenced_locally
  get(`api/sites/config?id=${encodeURIComponent(site.id)}`).then((d) => {
    fields = (d.fields || []).filter((f) => ["inputstring", "password", "inputbool", "inputselect", "displayinfo"].includes(f.type) && f.id !== "sitelink");
    for (const f of fields) values[f.id] = f.value ?? "";
  }).catch(() => (fields = []));

  const clean = (html) => String(html || "").replace(/<[^>]*>/g, " ").replace(/&nbsp;|&amp;/g, " ").replace(/\s+/g, " ").trim();

  async function save() {
    busy = true;
    try {
      await post("api/sites/add", { id: site.id, values });
      await post("api/sites/use", { id: site.id, use });
      // Read before closing: closing removes this panel.
      const after = done, name = site.name, again = site.configured;
      await closeLayer();
      toast(again ? `${name} updated` : `${name} added`);
      await after?.();
    } catch (err) { failed(err); busy = false; }
  }
</script>

<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
<div class="scrim" onclick={(ev) => { if (ev.target === ev.currentTarget) closeLayer(); }}>
  <div class="sheet dialog site-form" role="dialog" aria-modal="true" aria-label={site.name}>
    <h3>{site.name}</h3>
    {#if site.description}<p class="readout site-desc">{site.description}</p>{/if}
    <div class="field site-use"><span>Use it for</span>
      <div class="seg" role="radiogroup" aria-label="Use it for">
        {#each [["general", "Films & series"], ["anime", "Anime"], ["both", "Both"]] as [k, label] (k)}<button role="radio" aria-checked={use === k} onclick={() => (use = k)}>{label}</button>{/each}
      </div>
    </div>
    {#if fields === null}
      <div class="loading small"><div class="spinner" role="status" aria-label="Loading"></div></div>
    {:else}
      {#each fields as f (f.id)}
        {#if f.type === "displayinfo"}
          {#if clean(f.value)}<p class="readout site-desc">{clean(f.value).slice(0, 300)}</p>{/if}
        {:else if f.type === "inputbool"}
          <label class="field check-field"><input type="checkbox" bind:checked={values[f.id]} />{f.name}</label>
        {:else if f.type === "inputselect"}
          <label class="field"><span>{f.name}</span>
            <select bind:value={values[f.id]}>{#each Object.entries(f.options || {}) as [k, label] (k)}<option value={k}>{label}</option>{/each}</select>
          </label>
        {:else}
          <label class="field"><span>{f.name}</span>
            <input type={f.type === "password" ? "password" : "text"} bind:value={values[f.id]} autocomplete="off" spellcheck="false"
              placeholder={f.type === "password" && site.configured ? "Unchanged" : ""} />
          </label>
        {/if}
      {/each}
      <p class="readout site-desc">Adding checks the site from the NAS first, so it can take a few seconds.</p>
      <div class="dialog-actions">
        <button class="pill" onclick={() => closeLayer()}>Cancel</button>
        <button class="pill primary" disabled={busy} onclick={save}>{busy ? "Checking…" : site.configured ? "Save" : "Add"}</button>
      </div>
    {/if}
  </div>
</div>
