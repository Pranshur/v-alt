<script>
  // The Shared tab: folders shared with you, with who shared each and whether you can change it, and the folders you
  // share, with who's in each. Anyone on the NAS can share their folders; the owner also sees the shares between others.
  import Skeleton from "../common/Skeleton.svelte";
  import SettingsButton from "../common/SettingsButton.svelte";
  import Credits from "../common/Credits.svelte";
  import ThisPhone from "../common/ThisPhone.svelte";
  import Icon from "../common/Icon.svelte";
  import Empty from "../common/Empty.svelte";
  import { bytes, failed, get, post, toast, ui } from "../../helpers/state.svelte.js";
  import { folderHash, navigate, openLayer } from "../../helpers/state.svelte.js";
  import { askConfirm } from "../../helpers/state.svelte.js";
  import { endsText, folderHue, linkBadges, linkLive, opensText } from "../../helpers/logic.js";

  let d = $state(null);
  let problem = $state(null);
  const owner = $derived(ui.me?.role !== "member");
  async function refresh() {
    try {
      const j = await get("api/shares");
      d = j;
      problem = null;
    } catch (err) { problem = err.message || "Can't reach the NAS."; }
  }
  refresh();
  let links = $state([]);
  const loadLinks = () => get("api/links").then((j) => (links = j.links || [])).catch(() => {});
  loadLinks();
  async function copyLink(url) {
    try { await navigator.clipboard.writeText(url); toast("Link copied"); } catch { toast("Couldn't copy: open the link and copy it from there"); }
  }
  async function changeLink(l, change) {
    try { await post("api/links/change", { token: l.token, ...change }); toast("Link updated"); loadLinks(); } catch (err) { failed(err); }
  }
  function linkMenu(l) {
    openLayer("sheet", {
      title: l.name,
      items: [
        { icon: "copy", label: "Copy the link", run: () => copyLink(l.url) },
        { icon: "rename", label: "Expiry", next: () => openLayer("sheet", {
          title: "Make it last, from now",
          items: [[1, "1 hour"], [24, "1 day"], [168, "7 days"], [720, "30 days"]].map(([h, label]) => ({ icon: "", label, run: () => changeLink(l, { hours: h }) })),
        }) },
        { icon: "users", label: `Open limit${l.maxOpens ? ` · ${l.maxOpens}` : ""}`, next: () => openLayer("sheet", {
          title: `Opened ${l.opens} ${l.opens === 1 ? "time" : "times"} so far`,
          items: [[0, "No limit"], [1, "Once"], [5, "5 times"], [10, "10 times"], [25, "25 times"]].map(([n, label]) => ({ icon: "", label, run: () => changeLink(l, { opens: n }) })),
        }) },
        ...(navigator.share ? [{ icon: "external", label: "Send the link", run: () => navigator.share({ title: l.name, url: l.url }).catch(() => {}) }] : []),
        { icon: "trash", label: linkLive(l) ? "Stop link" : "Delete link", danger: true, run: async () => { await post("api/links/remove", { token: l.token }); toast(linkLive(l) ? "Link stopped" : "Link deleted"); loadLinks(); } },
      ],
    });
  }

  const ROLE = { editor: "Editor", reader: "Reader" };
  const others = (sh) => sh.people.map((p) => `${p.name} (${ROLE[p.role]})`).join(", ") || "Nobody yet";

  // Sharing a folder, or changing who's in a share and what each may do.
  let editing = $state(null);
  let folders = $state([]);
  async function loadFolders() {
    try {
      const j = await get("api/list?path=");
      folders = (j.entries || []).filter((e) => e.dir).map((e) => e.name);
    } catch { folders = []; }
  }
  function startShare() {
    editing = { isNew: true, what: owner ? "new" : "folder", path: "", name: "", roles: {} };
    loadFolders();
  }
  // The film and series library: given to people one by one, to watch and download.
  // The house too: its lights, AC and remotes, to use but not set up.
  const ACCESS = {
    media: { name: "Movies & TV Shows", who: "Who can watch and download", what: "They get the Media tab: your films and series, Continue watching, and finding and downloading more. They can't delete anything.", done: "Media access updated", open: "Open Media", to: "#/library/movies", icon: "video" },
    home: { name: "Home", who: "Who can use the house", what: "They get the Home tab: the lights, the AC and the remote buttons, and saving looks they like. They can't set things up, learn buttons or change schedules, and don't see the NAS.", done: "Home access updated", open: "Open Home", to: "#/home", icon: "house" },
  };
  const changeAccess = (kind) => (editing = { access: kind, name: ACCESS[kind].name, roles: Object.fromEntries(d.people.map((p) => [p.id, d[kind].some((m) => m.id === p.id) ? "on" : ""])) });
  function accessMenu(kind) {
    openLayer("sheet", {
      title: ACCESS[kind].name,
      items: [
        { icon: ACCESS[kind].icon, label: ACCESS[kind].open, run: () => navigate(ACCESS[kind].to) },
        { icon: "users", label: "Access", run: () => changeAccess(kind) },
      ],
    });
  }
  const change = (sh) => (editing = { isNew: false, name: sh.name, roles: Object.fromEntries(sh.people.map((p) => [p.id, p.role])) });
  function pickFolder(f) {
    if (!editing.name || editing.name === editing.path.split("/").pop()) editing.name = f;
    editing.path = f;
  }
  async function save(ev) {
    ev.preventDefault();
    if (editing.access) {
      const kind = editing.access;
      try {
        for (const p of d.people) {
          const on = editing.roles[p.id] === "on", had = d[kind].some((m) => m.id === p.id);
          if (on !== had) await post("api/people/change", { id: p.id, [kind]: on });
        }
        toast(ACCESS[kind].done);
        editing = null;
        refresh();
      } catch (err) { failed(err); }
      return;
    }
    const people = Object.entries(editing.roles).filter(([, r]) => r).map(([id, r]) => ({ id, editor: r === "editor" }));
    try {
      await post("api/shares/save", { name: editing.name.trim(), path: editing.isNew && editing.what === "folder" ? editing.path : "", people });
      toast(editing.isNew ? `${editing.name.trim()} is shared` : `${editing.name} updated`);
      editing = null;
      refresh();
    } catch (err) { failed(err); }
  }
  const stop = (sh) => askConfirm({
    title: `Stop sharing ${sh.name}?`, action: "Stop sharing",
    text: sh.mine ? "The others won't see it any more. Its files stay where they are." : `${sh.by} shared it. The others won't see it any more; its files stay where they are.`,
    run: async () => { await post("api/shares/remove", { name: sh.name }); toast(`${sh.name} isn't shared any more`); refresh(); },
  });
  // A shared file opens in the folder it's in.
  const open = (sh) => navigate(folderHash(sh.file ? sh.path.split("/").slice(0, -1).join("/") : sh.path));
  function menu(sh) {
    openLayer("sheet", {
      title: sh.name,
      items: [
        { icon: "folder", label: "Open it", run: () => open(sh) },
        ...(sh.mine ? [{ icon: "users", label: "Members", run: () => change(sh) }] : []),
        { icon: "trash", label: "Stop sharing it", danger: true, next: () => stop(sh) },
      ],
    });
  }
</script>

<header class="top">
  <div class="top-title">
    <h1>Shared</h1>
    {#if d}<span class="readout">{d.withMe.length + (d.media === true ? 1 : 0) + (d.home === true ? 1 : 0)} with you · {d.byMe.length + (Array.isArray(d.media) && d.media.length ? 1 : 0) + (Array.isArray(d.home) && d.home.length ? 1 : 0)} by you</span>{/if}
  </div>
  {#if d && !editing}<button class="square primary" aria-label="Share a folder" onclick={() => startShare()}><Icon name="plus" /></button>{/if}
  <SettingsButton />
</header>

{#if problem && !d}
  <Empty glyph="users" title="Shared isn't available" text={problem} />
{:else if d}
  {#if editing}
    <form class="card share-form" onsubmit={save}>
      {#if editing.access}
        <h2>{ACCESS[editing.access].name}</h2>
      {:else if editing.isNew}
        <h2>Share a folder</h2>
        {#if owner}
          <div class="field">What to share
            <div class="fp-chips">
              <button type="button" role="tab" aria-selected={editing.what === "new"} onclick={() => (editing.what = "new")}>A new folder</button>
              <button type="button" role="tab" aria-selected={editing.what === "folder"} onclick={() => (editing.what = "folder")}>One of your folders</button>
            </div>
          </div>
        {/if}
        {#if editing.what === "folder"}
          <div class="field">Which folder
              <div class="fp-chips">
                {#each folders as f (f)}<button type="button" role="tab" aria-selected={editing.path === f} onclick={() => pickFolder(f)}>{f}</button>{/each}
              </div>
              {#if !folders.length}<p class="sub">Make a folder in Files first.</p>{/if}
            </div>
        {/if}
        <label class="field">Name they'll see<input bind:value={editing.name} maxlength="40" required autocomplete="off" placeholder="Family" /></label>
      {:else}<h2>{editing.name}</h2>{/if}
      <div class="field">{editing.access ? ACCESS[editing.access].who : "Who can open it"}
        {#each d.people as p (p.id)}
          <div class="role-row">
            <span>{p.name}</span>
            <div class="seg small" role="radiogroup" aria-label="{p.name}'s access">
              {#each editing.access ? [["", "No"], ["on", "Yes"]] : [["", "No"], ["reader", "Reader"], ["editor", "Editor"]] as [v, l] (v)}
                <button type="button" role="radio" aria-checked={(editing.roles[p.id] || "") === v} onclick={() => (editing.roles[p.id] = v)}>{l}</button>
              {/each}
            </div>
          </div>
        {:else}<p class="sub">Nobody else is on this NAS yet.</p>{/each}
      </div>
      <p class="sub">{editing.access ? ACCESS[editing.access].what : "Readers can open, watch and download. Editors can also add, change and delete. Only the people picked see it, in their Shared tab."}</p>
      <div class="dialog-actions">
        <button type="button" class="pill" onclick={() => (editing = null)}>Cancel</button>
        <button class="pill primary" disabled={editing.isNew && editing.what === "folder" && !editing.path}>{editing.isNew ? "Share" : "Save"}</button>
      </div>
    </form>
  {/if}

  <!-- By you first (what you're in charge of), then with you, then links. One line under each name; faces show who has it. -->
  {#snippet faces(names)}
    {#if names.length}<span class="faces" aria-hidden="true">{#each names.slice(0, 3) as n, i (i)}<i style:--hue={folderHue(n)}>{n.trim().charAt(0).toUpperCase()}</i>{/each}{#if names.length > 3}<i class="more">+{names.length - 3}</i>{/if}</span>{/if}
  {/snippet}
  {#if Array.isArray(d.media) || d.byMe.length || owner}
    <h2 class="lib-row-title">By you</h2>
    {#if Array.isArray(d.media) || d.byMe.length}
      <div class="notes">
        {#if Array.isArray(d.media)}
          <button class="note-item share-item media-share" onclick={() => accessMenu("media")}>
            <span class="share-badge tint" style:--hue="225"><Icon name="video" /></span>
            <span class="note-text"><span class="note-title">Movies & TV Shows</span><span class="note-body">{d.media.length ? `With ${d.media.map((m) => m.name).join(", ")}` : "Watch & download · nobody yet"}</span></span>
            {@render faces(d.media.map((m) => m.name))}
          </button>
        {/if}
        {#if Array.isArray(d.home)}
          <button class="note-item share-item media-share" onclick={() => accessMenu("home")}>
            <span class="share-badge tint" style:--hue="20"><Icon name="house" /></span>
            <span class="note-text"><span class="note-title">Home</span><span class="note-body">{d.home.length ? `With ${d.home.map((m) => m.name).join(", ")}` : "Lights, AC & remotes · nobody yet"}</span></span>
            {@render faces(d.home.map((m) => m.name))}
          </button>
        {/if}
        {#each d.byMe as sh (sh.name)}
          <button class="note-item share-item" onclick={() => menu(sh)}>
            <span class="share-badge tint" style:--hue={folderHue(sh.name)}><Icon name="folder" /></span>
            <span class="note-text"><span class="note-title">{sh.name}</span><span class="note-body">With {others(sh)}{sh.used != null ? ` · ${bytes(sh.used)}` : ""}</span></span>
            {@render faces(sh.people.map((p) => p.name))}
          </button>
        {/each}
      </div>
    {:else if !editing}
      <button class="empty-card" onclick={() => startShare()}>Share a folder with someone on this NAS</button>
    {/if}
  {/if}

  <h2 class="lib-row-title">With you</h2>
  {#if d.withMe.length || d.media === true || d.home === true}
    <div class="notes">
      {#if d.media === true}
        <button class="note-item share-item" onclick={() => navigate("#/library/movies")}>
          <span class="share-badge tint" style:--hue="225"><Icon name="video" /></span>
          <span class="note-text"><span class="note-title">Movies & TV Shows</span><span class="note-body">Watch & download · in Media</span></span>
        </button>
      {/if}
      {#if d.home === true}
        <button class="note-item share-item" onclick={() => navigate("#/home")}>
          <span class="share-badge tint" style:--hue="20"><Icon name="house" /></span>
          <span class="note-text"><span class="note-title">Home</span><span class="note-body">Lights, AC & remotes · in Home</span></span>
        </button>
      {/if}
      {#each d.withMe as sh (sh.name)}
        <button class="note-item share-item" onclick={() => open(sh)}>
          <span class="share-badge tint" style:--hue={folderHue(sh.name)}><Icon name="folder" /></span>
          <span class="note-text"><span class="note-title">{sh.name}<i class="role-chip {sh.role}">{ROLE[sh.role]}</i></span><span class="note-body">From {sh.by}</span></span>
          {@render faces([sh.by])}
        </button>
      {/each}
    </div>
  {:else}<p class="empty-card">Folders people share with you land here.</p>{/if}

  <h2 class="lib-row-title">Links</h2>
  {#if links.length}
    <div class="notes">
      {#each links as l (l.token)}
        <button class="note-item share-item" onclick={() => linkMenu(l)}>
          <span class="share-badge"><Icon name="external" /></span>
          <span class="note-text">
            <span class="note-title">{l.name}{#each linkBadges(l) as [label, tone] (label)}<i class="link-badge {tone}">{label}</i>{/each}</span>
            <span class="note-body">Anyone with the link · {endsText(l)} · {opensText(l)}{l.maxOpens ? "" : " · no limit"}{l.mine ? "" : ` · by ${l.by}`}</span>
          </span>
        </button>
      {/each}
    </div>
  {:else}
    <div class="notes">
      <button class="note-item share-item" onclick={() => navigate("#/files/")}>
        <span class="share-badge"><Icon name="external" /></span>
        <span class="note-text"><span class="note-title">Make a link</span><span class="note-body">From Share on any file</span></span>
        <span class="chev"><Icon name="next" /></span>
      </button>
    </div>
  {/if}

  {#if d.others.length}
    <h2 class="lib-row-title">Between others</h2>
    <div class="notes">
      {#each d.others as sh (sh.name)}
        <button class="note-item share-item" onclick={() => menu(sh)}>
          <span class="person-badge share-badge"><Icon name="folder" /></span>
          <span class="note-text">
            <span class="note-title">{sh.name}</span>
            <span class="note-body">From {sh.by} · {bytes(sh.used || 0)}</span>
            <span class="note-body">With {others(sh)}</span>
          </span>
        </button>
      {/each}
    </div>
  {/if}
{:else}
  <Skeleton kind="rows" />
{/if}
