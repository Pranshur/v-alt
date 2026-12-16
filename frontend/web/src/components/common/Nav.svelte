<script>
  import { onMount } from "svelte";
  import Icon from "./Icon.svelte";
  import { isSelecting } from "../../helpers/state.svelte.js";
  import { openTab, route } from "../../helpers/state.svelte.js";
  import { ui } from "../../helpers/state.svelte.js";
  import { cast, castOpen, castToggle } from "../../helpers/media.svelte.js";

  const TABS = [["files", "Files", "folder"], ["photos", "Gallery", "image"], ["torrents", "Media", "video"], ["shared", "Shared", "users"], ["home", "Home", "house"]];
  // Someone let in has Media and Home only when the owner gave them those; their Home has the house, not the NAS.
  const tabs = $derived(ui.me?.role === "member" ? TABS.filter(([id]) => (id !== "home" || ui.me.home) && (id !== "torrents" || ui.me.media)) : TABS);
  // The NAS is a device in Home: its page and the pages it opens keep the Home tab lit.
  const PARENT = { search: "files", starred: "files", private: "files", nas: "home", insights: "home", backup: "home", people: "shared", services: "home", library: "torrents", notifications: "home", trash: "files", album: "photos", browse: "torrents", sites: "torrents" };
  // A shared folder, opened from the Shared tab, keeps that tab lit.
  const active = $derived(route.view === "files" && /^Shared(\/|$)/.test(route.path) ? "shared" : PARENT[route.view] || route.view);
  let knobX = $state(0), knobW = $state(0), still = $state(true);
  let buttons = {};
  const away = $derived(isSelecting());

  // While something plays on a TV, the bar has a second page: swiped left, the tabs give way to what's casting, in the
  // same glass and size; swiped right, back. Two dots below say there's another page.
  let page = $state(0); // 0 the tabs, 1 casting
  let tabsW = $state(0), drag = $state(null), swiped = false;
  let x0 = 0, y0 = 0;
  $effect(() => { if (!cast.now) page = 0; });
  const offset = $derived(drag ?? -page * tabsW);
  function down(ev) { if (!cast.now) return; x0 = ev.clientX; y0 = ev.clientY; swiped = false; }
  function move(ev) {
    if (!cast.now || !x0) return;
    const dx = ev.clientX - x0, dy = ev.clientY - y0;
    if (drag === null && (Math.abs(dx) < 10 || Math.abs(dx) < Math.abs(dy))) return;
    swiped = true;
    drag = Math.max(-tabsW, Math.min(0, -page * tabsW + dx));
  }
  function up(ev) {
    if (drag !== null) {
      const dx = ev.clientX - x0;
      if (dx < -36) page = 1;
      else if (dx > 36) page = 0;
      drag = null;
    }
    x0 = 0;
  }
  // A swipe isn't also a tap on the tab it started on.
  const tap = (fn) => () => { if (swiped) { swiped = false; return; } fn(); };

  function place() {
    const b = buttons[active];
    if (!b) return;
    knobX = b.offsetLeft;
    knobW = b.offsetWidth;
  }
  $effect(() => { active; place(); });
  onMount(() => {
    place();
    // The first position, and the width once the font has arrived, shouldn't slide.
    document.fonts?.ready.then(() => { still = true; place(); requestAnimationFrame(() => requestAnimationFrame(() => (still = false))); });
  });
</script>

<nav class="nav" aria-label="Sections" class:away={away} class:paged={!!cast.now} style:width={cast.now && tabsW ? `${tabsW + 10}px` : null}
  onpointerdown={down} onpointermove={move} onpointerup={up} onpointercancel={up}>
  <div class="nav-track" class:dragging={drag !== null} style:transform="translateX({offset}px)">
    <div class="nav-tabs" bind:clientWidth={tabsW} inert={page === 1}>
      <div class="nav-knob" class:still class:gone={!buttons[active]} style:transform="translateX({knobX}px)" style:width="{knobW}px"></div>
      {#each tabs as [id, label, glyph] (id)}
        <button bind:this={buttons[id]} aria-current={id === active ? "page" : undefined} onclick={tap(() => openTab(id))}>
          <span class="nav-icon"><Icon name={glyph} /></span><span class="nav-label">{label}</span>
          {#if id === "home" && ui.alertLevel && id !== active}<span class="dot {ui.alertLevel}" aria-label="NAS needs attention"></span>
          {:else if id === "home" && ui.unread && id !== active}<span class="dot unread" aria-label="{ui.unread} new notifications"></span>{/if}
        </button>
      {/each}
    </div>
    {#if cast.now}
      <div class="nav-cast" style:width="{tabsW}px" inert={page === 0} role="region" aria-label="Playing on {cast.now.device}">
        <button class="nav-cast-open" onclick={tap(castOpen)} aria-label="Open the remote for {cast.now.title}">
          {#if cast.now.poster}<img src={cast.now.poster} alt="" />{:else}<span class="nav-cast-art"><Icon name="cast" /></span>{/if}
          <span class="nav-cast-text"><b>{cast.now.title}</b><small><Icon name="cast" />{cast.now.device}</small></span>
        </button>
        <button class="nav-cast-play" aria-label={cast.now.playing ? "Pause" : "Play"} onclick={tap(castToggle)}><Icon name={cast.now.playing ? "pause" : "play"} /></button>
      </div>
    {/if}
  </div>
</nav>
{#if cast.now && !away}
  <div class="nav-dots" aria-hidden="true"><i class:on={page === 0}></i><i class:on={page === 1}></i></div>
{/if}
