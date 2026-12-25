<script>
  import { inApp } from "./helpers/state.svelte.js";
  import { onMount } from "svelte";
  // Pages beyond Files, the Gallery and Search load when first opened, and in the background once V-alt is idle,
  // so it opens fast and the rest is there by the time it's wanted.
  const pages = {
    nas: () => import("./components/nas/Nas.svelte"),
    trash: () => import("./components/files/Trash.svelte"),
    notifications: () => import("./components/nas/Notifications.svelte"),
    people: () => import("./components/shared/People.svelte"),
    library: () => import("./components/media/Library.svelte"),
    services: () => import("./components/nas/Services.svelte"),
    shared: () => import("./components/shared/Shared.svelte"),
    starred: () => import("./components/files/Starred.svelte"),
    private: () => import("./components/files/Private.svelte"),
    insights: () => import("./components/nas/Insights.svelte"),
    backup: () => import("./components/nas/BackupPage.svelte"),
    home: () => import("./components/home/HomePage.svelte"),
    album: () => import("./components/photos/Album.svelte"),
    browse: () => import("./components/media/Browse.svelte"),
    sites: () => import("./components/media/Sites.svelte"),
    mediasettings: () => import("./components/media/MediaSettings.svelte"),
    queue: () => import("./components/media/Queue.svelte"),
    settings: () => import("./components/nas/Settings.svelte"),
  };
  const loaded = $state({});
  const pageFor = (view) => {
    if (!loaded[view] && pages[view]) pages[view]().then((m) => (loaded[view] = m.default));
    return loaded[view];
  };
  const Page = $derived(pageFor(route.view));
  onMount(() => {
    const idle = window.requestIdleCallback || ((f) => setTimeout(f, 1500));
    idle(() => Object.keys(pages).forEach(pageFor));
    // Watch together: on a phone, an invite shows here (on a TV, its own screen does: TvParty).
    setTimeout(() => {
      if (document.documentElement.classList.contains("tv-shell") || !ui.me?.media) return;
      import("./components/tv/TvParty.svelte").then((m) => { partyMod = m; m.watchParties(false); });
    }, 3000);
  });
  let partyMod = $state(null);
  const invite = $derived(partyMod?.party.invite || null);
  function answer(join) {
    const id = invite.id;
    partyMod.party.dismissed[id] = true;
    partyMod.party.invite = null;
    partyMod.act(join ? "join" : "decline", 0, id).then(() => { if (join) toast("Joined. Open V-alt on your TV to watch."); });
  }
  import Files from "./components/files/Files.svelte";
  import Photos from "./components/photos/Photos.svelte";
  import Search from "./components/files/Search.svelte";
  import Empty from "./components/common/Empty.svelte";
  import Nav from "./components/common/Nav.svelte";
  import Layers from "./components/common/Layers.svelte";
  import Icon from "./components/common/Icon.svelte";
  import SelectBar from "./components/common/SelectBar.svelte";
  import { isSelecting, selectAll, selectedEntries, selection, endSelect } from "./helpers/state.svelte.js";
  import { trashMany } from "./helpers/state.svelte.js";
  import { startRouter, route } from "./helpers/state.svelte.js";
  import { every, get, load, post, toast, ui } from "./helpers/state.svelte.js";
  import { addUploads, filesFromDrop, stopUploads, togglePause, uploads } from "./helpers/state.svelte.js";
  import { navigate, glow } from "./helpers/state.svelte.js";
  // Each tab's own light, for pages that don't take it from a picture or a lamp.
  const GLOWS = {
    files: { a: "rgba(150, 150, 175, .2)", b: "rgba(90, 90, 120, .12)" }, search: { a: "rgba(150, 150, 175, .2)" },
    photos: { a: "rgba(255, 150, 80, .26)", b: "rgba(80, 160, 255, .22)" }, album: { a: "rgba(255, 150, 80, .2)", b: "rgba(80, 160, 255, .16)" },
    library: { a: "rgba(70, 120, 200, .26)", b: "rgba(120, 80, 200, .18)" }, browse: { a: "rgba(70, 120, 200, .22)" },
    shared: { a: "rgba(10, 132, 255, .3)", b: "rgba(94, 92, 230, .2)" }, people: { a: "rgba(10, 132, 255, .24)" },
    home: { a: "rgba(94, 92, 230, .28)", b: "rgba(255, 55, 95, .14)" },
    nas: { a: "rgba(48, 209, 88, .18)", b: "rgba(10, 132, 255, .16)" },
    settings: { a: "rgba(94, 92, 230, .24)", b: "rgba(10, 132, 255, .14)" }, mediasettings: { a: "rgba(70, 120, 200, .22)" },
    queue: { a: "rgba(214, 120, 60, .24)", b: "rgba(70, 110, 220, .18)" },
  };
  const lit = $derived(glow.view === route.view ? glow : GLOWS[route.view] || {});

  // Keyboard, for a computer: / searches, Ctrl+A selects everything, Delete moves the selection to Trash.
  function onKey(ev) {
    if (ev.target.closest?.("input, textarea") || document.querySelector(".scrim, .viewer")) return;
    if (ev.key === "/" && route.view !== "search") { ev.preventDefault(); navigate("#/search/"); }
    else if (isSelecting() && (ev.ctrlKey || ev.metaKey) && ev.key.toLowerCase() === "a") { ev.preventDefault(); selectAll(); }
    else if (isSelecting() && (ev.key === "Delete" || ev.key === "Backspace")) {
      ev.preventDefault();
      const items = selectedEntries();
      endSelect().then(() => trashMany(items));
    }
  }

  startRouter();

  // Back, or leaving the page any other way, ends a selection.
  const selecting = $derived(isSelecting());
  $effect(() => { if (!selecting) selection.clear(); });

  // A short start-up flourish, once per session. It never blocks a tap.
  let booting = $state(false);
  try {
    if (!sessionStorage.getItem("vault-booted")) {
      sessionStorage.setItem("vault-booted", "1");
      booting = true;
      setTimeout(() => (booting = false), 640);
    }
  } catch { /* simply no flourish */ }

  async function checkHealth() {
    try {
      const d = await load("api/health", () => {});
      const a = d.health?.alerts || [];
      ui.alertLevel = a.some((x) => x.level === "critical") ? "critical" : a.length ? "warning" : null;
      ui.unread = (await get("api/notifications")).unread;
    } catch { /* the tabs still work without the dot */ }
  }

  let dragging = $state(false);
  let depth = 0;
  const hasFiles = (ev) => [...(ev.dataTransfer?.types || [])].includes("Files");

  // A page wider than the phone can be dragged sideways. If one ever is, the NAS hears which element stuck out, once
  // per page, so the cause can be fixed: real phones and real file names find cases tests don't.
  const reported = new Set();
  $effect(() => {
    const key = route.key, page = location.hash || "#/";
    const t = setTimeout(() => {
      const w = document.documentElement.clientWidth;
      let worst = null;
      for (const e of document.querySelectorAll(".page *")) {
        const r = e.getBoundingClientRect();
        if (r.width && r.right > w + 1 && !e.closest(".shelves, .fp-chips, .virtual, .lib-rail, .lib-stage, .pl-strip, .genre-chips") && getComputedStyle(e).position !== "fixed" && (!worst || r.right > worst.right)) worst = { e, right: r.right };
      }
      if (!worst) return;
      const what = worst.e.tagName.toLowerCase() + (typeof worst.e.className === "string" && worst.e.className ? "." + worst.e.className.trim().split(/\s+/).join(".") : "");
      const id = page.split("/").slice(0, 2).join("/") + what;
      if (reported.has(id)) return;
      reported.add(id);
      post("api/layout-report", { page: page.split("/").slice(0, 2).join("/"), element: what, width: w, right: Math.round(worst.right) }).catch(() => {});
    }, 1500);
    return () => { clearTimeout(t); void key; };
  });

  // Who's signed in decides what's offered: someone the owner let in has no NAS status or downloads to check.
  onMount(() => {
    let stop = () => {};
    // Not reached (the client then reconnects by itself): carry on as the owner until the NAS says who this is.
    get("api/me").catch(() => ({ role: "owner", guessed: true })).then((me) => {
      ui.me = me;
      if (me.role === "member") return;
      checkHealth();
      stop = every(30000, checkHealth);
    });
    return () => stop();
  });
</script>

<svelte:window onkeydown={onKey} />
<svelte:document
  ondragenter={(ev) => { if (hasFiles(ev) && route.view === "files") { depth++; dragging = true; } }}
  ondragleave={() => { if (depth > 0 && --depth === 0) dragging = false; }}
  ondragover={(ev) => { if (route.view === "files") ev.preventDefault(); }}
  ondrop={(ev) => {
    ev.preventDefault();
    depth = 0;
    dragging = false;
    if (route.view === "files") { const at = route.path; filesFromDrop(ev.dataTransfer).then(({ files, rels }) => addUploads(files, at, rels)); }
  }}
/>

<!-- The light behind the top of the page: its picture, blurred, or its colours; it fades from one page's to the next. -->
<div class="glow" aria-hidden="true" style:--g1={lit.a || "transparent"} style:--g2={lit.b || "transparent"}>
  {#key lit.img}{#if lit.img}<img src={lit.img} alt="" decoding="async" />{/if}{/key}
</div>
{#key route.key}
  <main class="page" class:enter={!route.pop}>
    {#if route.view === "tv"}<!-- A TV title page: the TV's screens draw it; the phone's pages stay idle. -->
    {:else if route.view === "photos"}<Photos />
    {:else if route.view === "nas"}{#if Page}<Page />{/if}
    {:else if route.view === "trash"}{#if Page}<Page />{/if}
    {:else if route.view === "search"}<Search />
    {:else if route.view === "starred"}{#if Page}<Page />{/if}
    {:else if route.view === "private"}{#if Page}<Page />{/if}
    {:else if route.view === "insights"}{#if Page}<Page />{/if}
    {:else if route.view === "backup"}{#if Page}<Page />{/if}
    {:else if route.view === "home"}{#if Page}<Page />{/if}
    {:else if route.view === "album"}{#if Page}<Page />{/if}
    {:else if ["browse", "sites"].includes(route.view) && ui.me && !ui.me.downloads}<Empty glyph="download" title="Downloads is off" text="It's an add-on. The NAS's owner can turn it on in Media settings." />
    {:else if route.view === "browse"}{#if Page}<Page />{/if}
    {:else if route.view === "sites"}{#if Page}<Page />{/if}
    {:else if route.view === "notifications"}{#if Page}<Page />{/if}
    {:else if route.view === "people"}{#if Page}<Page />{/if}
    {:else if route.view === "services"}{#if Page}<Page />{/if}
    {:else if route.view === "mediasettings"}{#if Page}<Page />{/if}
    {:else if route.view === "queue"}{#if Page}<Page />{/if}
    {:else if route.view === "settings"}{#if Page}<Page />{/if}
    {:else if route.view === "shared"}{#key route.path}{#if Page}<Page />{/if}{/key}
    {:else if route.view === "library"}{#key route.path}{#if Page}<Page />{/if}{/key}
    {:else}<Files />{/if}
  </main>
{/key}

<Nav />
{#if invite}
  <div class="party-inv" role="alertdialog" aria-label="Invite to watch together">
    <div class="party-text"><b>{invite.by} invites you</b><span>Watch {invite.title} together</span></div>
    <div class="party-btns"><button class="party-no" onclick={() => answer(false)}>Not now</button><button class="party-yes" onclick={() => answer(true)}>Join</button></div>
  </div>
{/if}
{#if selecting}<SelectBar />{/if}
<Layers />

<!-- Opening: V-alt's mark, as on its icon. Inside the Android app, its own launch screen shows the icon already. -->
{#if booting && !inApp}
  <div class="boot" aria-hidden="true">
    <svg viewBox="0 0 1024 1024"><path d="M280 290 L512 752 L744 290" /><circle cx="512" cy="352" r="50" /><path class="boot-slot" d="M492 376 L532 376 L546 458 L478 458 Z" /></svg>
  </div>
{/if}

{#if uploads.active}
  <div class="uploads" class:waiting={uploads.waiting} role="status">
    <div class="uploads-head">
      <div class="uploads-text">
        <div class="uploads-name">{uploads.name}</div>
        <div class="uploads-meta">{uploads.count > 1 ? `${uploads.index} of ${uploads.count} · ` : ""}{uploads.meta}</div>
      </div>
      <button class="more" aria-label={uploads.paused ? "Resume uploads" : "Pause uploads"} onclick={togglePause}><Icon name={uploads.paused ? "resume" : "pause"} /></button>
      <button class="more" aria-label="Stop uploading" onclick={stopUploads}><Icon name="close" /></button>
    </div>
    <div class="bar"><i style:transform="scaleX({uploads.progress})"></i></div>
  </div>
{/if}

{#if ui.toast}
  {#key ui.toast.id}
    <div class="toast" class:lift={uploads.active} role="status">
      <span>{ui.toast.message}</span>
      {#if ui.toast.action}
        <button onclick={() => { const a = ui.toast.action; ui.toast = null; a.run(); }}>{ui.toast.action.label}</button>
      {/if}
    </div>
  {/key}
{/if}

{#if dragging}<div class="dropzone">Drop to upload</div>{/if}
