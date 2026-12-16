<script>
  // The people you've let in to the NAS: how much each uses, their storage limits, adding and removing them.
  import Skeleton from "../common/Skeleton.svelte";
  import Icon from "../common/Icon.svelte";
  import Empty from "../common/Empty.svelte";
  import { bytes, failed, get, post, toast } from "../../helpers/state.svelte.js";
  import { askConfirm, askName } from "../../helpers/state.svelte.js";
  import { goBack, navigate, openLayer } from "../../helpers/state.svelte.js";

  let data = $state(null);
  let problem = $state(null);
  let adding = $state(false);
  let form = $state({ name: "", login: "", quotaGB: "" });
  let busy = $state(false);

  // Who was just added, for the one step left in Tailscale.
  let added = $state(null);

  async function refresh(fresh = false) {
    try {
      const d = await get(`api/people${fresh ? "?fresh=1" : ""}`);
      data = d;
      problem = null;
    } catch (err) { problem = err.message || "Can't reach the NAS."; }
  }
  refresh();

  async function add(ev) {
    ev.preventDefault();
    busy = true;
    try {
      const quotaGB = form.quotaGB === "" ? 0 : Number(form.quotaGB);
      await post("api/people/add", { name: form.name, login: form.login, quotaGB });
      added = { name: form.name, login: form.login };
      form = { name: "", login: "", quotaGB: "" };
      adding = false;
      await refresh(true);
    } catch (err) { failed(err); }
    busy = false;
  }

  // Someone removed: their files wait 30 days, to bring them back or delete sooner. Never looked through: they're theirs.
  const daysLeft = (t) => Math.max(0, Math.ceil((t * 1000 - Date.now()) / 86400000));
  function removedMenu(x) {
    openLayer("sheet", {
      title: `${x.name} · ${x.login}`,
      items: [
        { icon: "restore", label: `Restore ${x.name}`, run: async () => {
          try { await post("api/people/restore", { folder: x.folder }); toast(`${x.name} is back, with their files`); refresh(true); } catch (err) { failed(err); }
        } },
        { icon: "trash", label: "Delete files", danger: true, next: () => askConfirm({
          title: `Delete ${x.name}'s files now?`, text: "Everything in their space is deleted for good, straight away.", action: "Delete",
          run: async () => { await post("api/people/forget", { folder: x.folder }); toast(`${x.name}'s files deleted`); refresh(true); },
        }) },
      ],
    });
  }

  function menu(m) {
    openLayer("sheet", {
      title: `${m.name} · ${m.login}`,
      items: [
        { icon: "drive", label: "Storage limit", next: () => askName({
          title: "Storage limit in GB (0 for none)", initial: m.quota ? String(m.quota / 1e9) : "", action: "Save",
          submit: async (v) => {
            const n = Number(v);
            if (!(n >= 0)) throw new Error("Enter a number of GB, or 0 for no limit.");
            await post("api/people/change", { id: m.id, quotaGB: n });
            toast(n ? `${m.name} can now use up to ${n} GB` : `${m.name} has no storage limit`);
            refresh();
          },
        }) },
        { icon: "copy", label: m.backup ? "Exclude from backup" : "Include in backup", run: async () => {
          try { await post("api/people/change", { id: m.id, backup: !m.backup }); } catch (err) { failed(err); return; }
          toast(m.backup ? `${m.name}'s files are left out of the backup from tonight` : `${m.name}'s files are backed up from tonight`);
          refresh();
        } },
        { icon: "trash", label: `Remove ${m.name}`, danger: true, next: () => askConfirm({
          title: `Remove ${m.name}?`, text: `They won't be able to get in any more. Their files are kept for 30 days, in case you want them back, then deleted.`, action: "Remove",
          run: async () => { await post("api/people/change", { id: m.id, remove: true }); toast(`${m.name} removed`); refresh(); },
        }) },
      ],
    });
  }

  const pct = (used, of) => Math.min(100, Math.max(0.6, (used / of) * 100));
</script>

<header class="top">
  <button class="square" aria-label="Back" onclick={goBack}><Icon name="back" /></button>
  <div class="top-title">
    <h1>People</h1>
    {#if data}<span class="readout">{data.members.length ? `${data.members.length} ${data.members.length === 1 ? "person" : "people"} besides you` : "Only you, so far"}</span>{/if}
  </div>
  <button class="square primary" aria-label="Add someone" onclick={() => (adding = !adding)}><Icon name={adding ? "close" : "plus"} /></button>
</header>

{#if adding}
  <form class="card people-form" onsubmit={add}>
    <h2>Add someone</h2>
    <label class="field">Name<input bind:value={form.name} maxlength="40" required autocomplete="off" placeholder="Asha" /></label>
    <label class="field">Their Tailscale login<input bind:value={form.login} type="email" required autocomplete="off" placeholder="asha@gmail.com" /></label>
    <label class="field">Storage limit in GB (optional)<input bind:value={form.quotaGB} type="number" min="0" step="1" inputmode="numeric" placeholder="No limit" /></label>
    <p class="sub">They get their own private space, which only they and you can see, and the shared folders you put them in. They can't see your files, downloads or the NAS's settings.</p>
    <div class="dialog-actions"><button class="pill primary" disabled={busy}>Add</button></div>
  </form>
{/if}

{#if added}
  <section class="card next-step">
    <h2>{added.name} is added: one step left</h2>
    <ol>
      <li>Open Tailscale's admin page and go to <b>Machines</b>.</li>
      <li>Open <b>nas</b>, choose <b>Share</b>, and invite <b>{added.login}</b>.</li>
      <li>Once they accept, they open the same address you use. They'll see their own space and Shared.</li>
    </ol>
    <div class="dialog-actions"><button class="pill" onclick={() => (added = null)}>Done</button></div>
  </section>
{/if}

{#if problem && data}<div class="banner lvl-warning"><Icon name="info" />{problem}</div>{/if}
{#if problem && !data}
  <Empty glyph="info" title="People aren't available" text={problem} />
{:else if data}
  <section class="card">
    <h2>Storage by person</h2>
    <div class="kinds">
      <div class="kind-row"><span>You</span><span class="kind-bar"><i style:width="{pct(data.owner, data.total)}%"></i></span><span class="kind-val">{bytes(data.owner)}</span></div>
      <div class="kind-row"><span>Shared</span><span class="kind-bar"><i style:width="{pct(data.shared, data.total)}%"></i></span><span class="kind-val">{bytes(data.shared)}</span></div>
      {#each data.members as m (m.id)}
        <div class="kind-row"><span>{m.name}</span><span class="kind-bar"><i style:width="{pct(m.used, data.total)}%"></i></span><span class="kind-val">{bytes(m.used)}</span></div>
      {/each}
      {#if data.removedUsed}<div class="kind-row"><span>Removed people</span><span class="kind-bar"><i style:width="{pct(data.removedUsed, data.total)}%"></i></span><span class="kind-val">{bytes(data.removedUsed)}</span></div>{/if}
      <div class="kind-row quiet"><span>Free</span><span class="kind-bar"></span><span class="kind-val">{bytes(data.free)}</span></div>
    </div>
  </section>

  {#if data.members.length}
    <div class="notes people-list">
      {#each data.members as m (m.id)}
        <button class="note-item" onclick={() => menu(m)}>
          <span class="person-badge">{m.name.slice(0, 1).toUpperCase()}</span>
          <span class="note-text">
            <span class="note-title">{m.name}</span>
            <span class="note-body">{m.login}</span>
            <span class="note-body">{bytes(m.used)}{m.quota ? ` of ${bytes(m.quota)}` : " used · no limit"}{m.backup === false ? " · not backed up" : ""}</span>
            {#if m.quota}<span class="hairmeter in-card" role="img" aria-label="{((m.used / m.quota) * 100).toFixed(0)}% of their limit"><i style:width="{pct(m.used, m.quota)}%" class:full={m.used >= m.quota * 0.9}></i></span>{/if}
          </span>
        </button>
      {/each}
    </div>
  {:else if !adding}
    <Empty glyph="users" title="Share your NAS" text="Add someone with their Tailscale login. They get a private space and Shared, and you can see how much each person uses.">
      <button class="pill primary" onclick={() => (adding = true)}>Add someone</button>
    </Empty>
  {/if}
  {#if data.removed?.length}
    <h2 class="lib-row-title">Removed</h2>
    <div class="notes removed-list">
      {#each data.removed as x (x.folder)}
        <button class="note-item" onclick={() => removedMenu(x)}>
          <span class="person-badge removed-badge">{x.name.slice(0, 1).toUpperCase()}</span>
          <span class="note-text">
            <span class="note-title">{x.name}</span>
            <span class="note-body">{bytes(x.used)} kept · deleted for good in {daysLeft(x.deletes)} {daysLeft(x.deletes) === 1 ? "day" : "days"}</span>
          </span>
        </button>
      {/each}
    </div>
  {/if}
  <p class="readout note-foot">What each person can see (shared folders, your films and series) is set in the Shared tab. Usage is counted every 10 minutes.</p>
  <div class="note-actions">
    <button class="btn-soft" onclick={() => navigate("#/shared")}>Open Shared</button>
    <button class="btn-soft" onclick={() => refresh(true)}>Count usage</button>
  </div>
{:else}
  <Skeleton kind="rows" />
{/if}
