<script>
  // Sharing one file or folder from wherever it is: with people on this NAS, each as a reader or an editor, or as a
  // link anyone can open, without Tailscale, until it runs out.
  import Icon from "../common/Icon.svelte";
  import { failed, get, post, toast } from "../../helpers/state.svelte.js";
  import { closeLayer } from "../../helpers/state.svelte.js";
  import { loadMarks } from "../../helpers/state.svelte.js";
  import { endsText, linkBadges, linkLive, opensText } from "../../helpers/logic.js";

  let { entry } = $props();
  let tab = $state("people");

  // Share names can only have letters, digits, spaces, dots, dashes and underscores; a file keeps its extension.
  const tidy = (n) => {
    let s = n.replace(/[^A-Za-z0-9 ._-]+/g, " ").replace(/\s+/g, " ").trim();
    if (!/^[A-Za-z0-9]/.test(s)) s = ("Shared " + s).trim();
    if (s.length > 40) {
      const ext = s.match(/\.[A-Za-z0-9]{1,5}$/)?.[0] || "";
      s = s.slice(0, 40 - ext.length).trim() + ext;
    }
    return s;
  };
  // svelte-ignore state_referenced_locally
  let name = $state(tidy(entry.name));
  let roles = $state({});
  let d = $state(null);
  let existing = $state(null);
  // svelte-ignore state_referenced_locally
  get("api/shares").then((j) => {
    d = j;
    existing = j.byMe.find((s) => s.path === entry.path) || null;
    if (existing) {
      name = existing.name;
      roles = Object.fromEntries(existing.people.map((p) => [p.id, p.role]));
    }
  }).catch(() => (d = { people: [], byMe: [] }));
  async function share() {
    const people = Object.entries(roles).filter(([, r]) => r).map(([id, r]) => ({ id, editor: r === "editor" }));
    try {
      await post("api/shares/save", { name: name.trim(), path: entry.path, people });
      toast(existing ? `${existing.name} updated` : `${entry.name} is shared`);
      loadMarks(true);
      closeLayer();
    } catch (err) { failed(err); }
  }
  async function stopSharing() {
    try {
      await post("api/shares/remove", { name: existing.name });
      toast(`${entry.name} isn't shared any more`);
      loadMarks(true);
      closeLayer();
    } catch (err) { failed(err); }
  }

  // Links
  const LIFE = [[1, "1 hour"], [24, "1 day"], [168, "7 days"], [720, "30 days"]];
  const OPENS = [[0, "No limit"], [1, "Once"], [5, "5 times"], [10, "10 times"], [25, "25 times"]];
  let hours = $state(24);
  let opens = $state(0);
  // A link being changed: how long from now, and how many opens.
  let changing = $state(null);
  let links = $state([]);
  const loadLinks = () => { loadMarks(true); return get("api/links?path=" + encodeURIComponent(entry.path)).then((j) => (links = j.links || [])).catch(() => {}); };
  loadLinks();
  async function copy(url) {
    try { await navigator.clipboard.writeText(url); toast("Link copied"); } catch { toast("Press and hold the link to copy it"); }
  }
  const send = (url) => (navigator.share ? navigator.share({ title: entry.name, url }).catch(() => {}) : copy(url));
  async function makeLink() {
    try {
      const res = await post("api/links", { path: entry.path, hours, opens });
      await loadLinks();
      send(res.url);
    } catch (err) { failed(err); }
  }
  async function stopLink(l) {
    try { await post("api/links/remove", { token: l.token }); toast("Link stopped"); loadLinks(); } catch (err) { failed(err); }
  }
  async function saveChange(l) {
    try {
      await post("api/links/change", { token: l.token, ...(changing.hours ? { hours: changing.hours } : {}), opens: changing.opens });
      toast("Link updated");
      changing = null;
      loadLinks();
    } catch (err) { failed(err); }
  }
</script>

<div class="scrim" role="presentation" onclick={(ev) => { if (ev.target === ev.currentTarget) closeLayer(); }}>
  <div class="sheet share-sheet" role="dialog" aria-modal="true" aria-label="Share {entry.name}">
    <div class="share-head">
      <span class="info-name">Share {entry.name}</span>
      <button class="round" aria-label="Close" onclick={() => closeLayer()}><Icon name="close" /></button>
    </div>
    <div class="seg share-tabs" role="tablist" aria-label="How to share">
      <button role="tab" aria-selected={tab === "people"} onclick={() => (tab = "people")}>People on this NAS</button>
      <button role="tab" aria-selected={tab === "link"} onclick={() => (tab = "link")}>Link</button>
    </div>

    {#if tab === "people"}
      {#if !d}
        <div class="loading"><div class="spinner" role="status" aria-label="Loading"></div></div>
      {:else if !d.people.length}
        <p class="sub">Nobody else is on this NAS yet. Add people in Shared → People, or send a link instead.</p>
      {:else}
        {#if !existing}<label class="field">Name they'll see<input bind:value={name} maxlength="40" autocomplete="off" /></label>{/if}
        {#each d.people as p (p.id)}
          <div class="role-row">
            <span>{p.name}</span>
            <div class="seg small" role="radiogroup" aria-label="{p.name}'s access">
              {#each [["", "No"], ["reader", "Reader"], ["editor", "Editor"]] as [v, l] (v)}
                <button type="button" role="radio" aria-checked={(roles[p.id] || "") === v} onclick={() => (roles[p.id] = v)}>{l}</button>
              {/each}
            </div>
          </div>
        {/each}
        <p class="sub">Readers can open and download. Editors can also change and delete. It shows in their Shared tab.</p>
        <div class="dialog-actions">
          {#if existing}<button class="btn-soft danger" onclick={stopSharing}>Stop sharing</button>{/if}
          <button class="pill primary" disabled={!name.trim() || (!existing && !Object.values(roles).some(Boolean))} onclick={share}>{existing ? "Save" : "Share"}</button>
        </div>
      {/if}
    {:else}
      <p class="sub">Anyone with the link can open {entry.dir ? "this folder and download what's in it" : "and download this"}, without Tailscale, until it ends.</p>
      <div class="field">Lasts
        <div class="fp-chips" role="tablist" aria-label="Link lasts">
          {#each LIFE as [h, label] (h)}<button type="button" role="tab" aria-selected={hours === h} onclick={() => (hours = h)}>{label}</button>{/each}
        </div>
      </div>
      <div class="field">Can be opened
        <div class="fp-chips" role="tablist" aria-label="Can be opened">
          {#each OPENS as [n, label] (n)}<button type="button" role="tab" aria-selected={opens === n} onclick={() => (opens = n)}>{label}</button>{/each}
        </div>
      </div>
      <div class="dialog-actions"><button class="pill primary" onclick={makeLink}><Icon name="external" />Make a link</button></div>
      {#each links as l (l.token)}
        <div class="link-row">
          <span class="link-text"><b>{l.url.replace(/^https:\/\//, "")}</b><small>{#each linkBadges(l) as [label, tone] (label)}<i class="link-badge {tone}">{label}</i>{/each}{endsText(l)} · {opensText(l)}{l.mine ? "" : ` · by ${l.by}`}</small></span>
          <button class="round" aria-label="Copy link" onclick={() => copy(l.url)}><Icon name="copy" /></button>
          <button class="round" aria-label="Change link" onclick={() => (changing = changing?.token === l.token ? null : { token: l.token, hours: 0, opens: l.maxOpens })}><Icon name="rename" /></button>
          <button class="round" aria-label={linkLive(l) ? "Stop link" : "Delete link"} onclick={() => stopLink(l)}><Icon name={linkLive(l) ? "close" : "trash"} /></button>
        </div>
        {#if changing?.token === l.token}
          <div class="link-change">
            <div class="field">Make it last, from now
              <div class="fp-chips" role="tablist" aria-label="New length">
                <button type="button" role="tab" aria-selected={!changing.hours} onclick={() => (changing.hours = 0)}>Keep</button>
                {#each LIFE as [h, label] (h)}<button type="button" role="tab" aria-selected={changing.hours === h} onclick={() => (changing.hours = h)}>{label}</button>{/each}
              </div>
            </div>
            <div class="field">Can be opened
              <div class="fp-chips" role="tablist" aria-label="New open limit">
                {#each OPENS as [n, label] (n)}<button type="button" role="tab" aria-selected={changing.opens === n} onclick={() => (changing.opens = n)}>{label}</button>{/each}
              </div>
            </div>
            <div class="dialog-actions"><button class="pill" onclick={() => (changing = null)}>Cancel</button><button class="pill primary" onclick={() => saveChange(l)}>Save</button></div>
          </div>
        {/if}
      {/each}
    {/if}
  </div>
</div>
