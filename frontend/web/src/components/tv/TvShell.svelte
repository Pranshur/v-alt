<script>
  // V-alt on a TV, laid out as a TV app: a short menu across the top (where you are, lit), V-alt on the left and
  // the time on the right; below it the part chosen. Search, Home, Films and Series are the cinematic Media screens;
  // Photos is the gallery as rows of months; House and NAS are made for the TV too (the NAS a board to read; changing it is the phone's). Up from the top of a screen
  // reaches the menu; Back does too. Sizes and the look of where the remote is are tv.css's, for every TV screen.
  import { onMount, tick } from "svelte";
  import { fromApp } from "../../helpers/state.svelte.js";
  import Icon from "../common/Icon.svelte";
  import TvMedia from "./TvMedia.svelte";
  import TvPhotos from "./TvPhotos.svelte";
  import TvHouse from "./TvHouse.svelte";
  import TvNas from "./TvNas.svelte";
  import TvParty, { party, partyShown, watchParties, stopParties } from "./TvParty.svelte";
  import { navigate } from "../../helpers/state.svelte.js";
  import { ui } from "../../helpers/state.svelte.js";
  import "./tv.css";
  import { restoreAfterFilm } from "../../helpers/media.svelte.js";

  // My List is a row of Home; documents don't belong on a TV, so Files isn't here.
  const ITEMS = [
    { id: "search", label: "Search", icon: "search", media: "search" },
    { id: "media", label: "Home", media: "all" },
    { id: "films", label: "Films", media: "movie" },
    { id: "series", label: "Series", media: "tv" },
    { id: "photos", label: "Photos", photos: true },
    { id: "home", label: "House", house: true, owner: true, gap: true },
    { id: "nas", label: "NAS", nas: true, owner: true },
  ];
  const items = $derived(ITEMS.filter((x) => !x.owner || ui.me?.role !== "member"));
  const HOME = 1;


  // The time, as a TV shows it.
  let now = $state(new Date());
  const clock = $derived(now.toLocaleTimeString(undefined, { hour: "numeric", minute: "2-digit" }));

  let at = $state(0); // the part shown
  let onBar = $state(false); // where the remote is: the menu, or what's below it
  let barAt = $state(0); // the menu pill the remote is on
  let media = $state();
  // The highlight under the menu: it slides to the part shown (or, with the remote on the menu, the one it's on).
  let menuEl = $state();
  let glide = $state({ x: 0, w: 0 });
  $effect(() => {
    const i = onBar ? barAt : at;
    items;
    tick().then(() => {
      const pill = menuEl?.querySelectorAll(".tv-pill")[i];
      if (pill) glide = { x: pill.offsetLeft, w: pill.offsetWidth };
    });
  });
  const current = $derived(items[at]);
  // A part of the TV's own (not one of V-alt's phone pages under the menu).
  const own = (x) => !!(x && (x.media || x.photos || x.house || x.nas));

  function choose(i) {
    at = i;
    const x = items[i];
    document.documentElement.dataset.tvPart = own(x) ? "media" : "page";
    if (x.hash) navigate(x.hash);
  }

  async function enter() {
    if (barAt !== at) choose(barAt);
    onBar = false;
    document.documentElement.dataset.tvFocus = own(items[at]) ? "media" : "page";
    await tick();
    if (!own(items[at])) window.dispatchEvent(new Event("tv-enter-page"));
  }

  function toBar() {
    onBar = true;
    barAt = at;
    document.documentElement.dataset.tvFocus = "bar";
    document.activeElement?.blur?.();
  }

  // Watch together: an invite, choosing who, or the lobby, over whatever's shown; it has the remote meanwhile.
  let partier = $state();
  const partying = $derived(partyShown());
  function onPartyKey(ev) {
    if (!partying) return;
    const k = ev.key;
    if (!["ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight", "Enter", " "].includes(k)) return;
    ev.preventDefault();
    ev.stopImmediatePropagation();
    partier?.key(k);
  }

  let follow;
  function onKey(ev) {
    if (!onBar || partying) return;
    const k = ev.key;
    if (!["ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight", "Enter", " "].includes(k)) return;
    ev.preventDefault();
    ev.stopImmediatePropagation();
    if (k === "ArrowLeft" || k === "ArrowRight") {
      barAt = Math.max(0, Math.min(items.length - 1, barAt + (k === "ArrowLeft" ? -1 : 1)));
      // The screen follows the menu as the remote moves along it (a moment's pause, so flicking past doesn't load each).
      clearTimeout(follow);
      follow = setTimeout(() => { if (onBar && barAt !== at) choose(barAt); }, 280);
    }
    else if (k === "ArrowDown" || k === "Enter" || k === " ") enter();
  }

  // Back: a sheet open in a page closes; a title open closes; a page deeper than its top goes up a level; then the
  // remote goes to the menu; from the menu, Home; from Home's menu, out of V-alt.
  const pageBack = fromApp("Back", () => {
    if (partying) return partier?.back() ?? true;
    if (!onBar && own(current)) {
      if (media?.back()) return true;
      toBar();
      return true;
    }
    if (!onBar && pageBack?.()) return true;
    if (!onBar) { toBar(); return true; }
    if (at !== HOME) { choose(HOME); barAt = HOME; return true; }
    return false;
  });


  onMount(() => {
    document.documentElement.classList.add("tv", "tv-shell");
    choose(HOME);
    document.documentElement.dataset.tvFocus = "media";
    const ticker = setInterval(() => {
      now = new Date();
    }, 15000);
    window.addEventListener("keydown", onPartyKey, true);
    window.addEventListener("keydown", onKey, true);
    watchParties();
    const up = () => toBar();
    window.addEventListener("tv-up-edge", up);
    // Back from the player: the lights Movie mode dimmed come back.
    window.addEventListener("vault-resumed", restoreAfterFilm);
    return () => { stopParties(); clearInterval(ticker); window.removeEventListener("keydown", onPartyKey, true); window.removeEventListener("keydown", onKey, true); window.removeEventListener("tv-up-edge", up); window.removeEventListener("vault-resumed", restoreAfterFilm); };
  });
</script>

<header class="tv-bar" class:active={onBar}>
  <span class="tv-mark">V-alt</span>
  <nav class="tv-menu" aria-label="V-alt" bind:this={menuEl}>
    <i class="tv-glide" class:solid={onBar} style:transform="translate3d({glide.x}px, 0, 0)" style:width="{glide.w}px"></i>
    {#each items as x, i (x.id)}
      {#if x.gap}<i class="tv-sep"></i>{/if}
      <span class="tv-pill" class:icon={x.icon} class:here={i === at} class:on={onBar && i === barAt} role="button" aria-label={x.label} aria-current={i === at ? "page" : undefined}>
        {#if x.icon}<Icon name={x.icon} />{:else}{x.label}{/if}
      </span>
    {/each}
  </nav>
  <span class="tv-side">{clock}</span>
</header>


{#if current?.media}
  <TvMedia bind:this={media} filter={current.media} active={!onBar && !partying} onEdge={toBar} />
{:else if current?.photos}
  <TvPhotos bind:this={media} active={!onBar && !partying} onEdge={toBar} />
{:else if current?.house}
  <TvHouse bind:this={media} active={!onBar && !partying} onEdge={toBar} />
{:else if current?.nas}
  <TvNas bind:this={media} active={!onBar && !partying} onEdge={toBar} />
{/if}
<TvParty bind:this={partier} />

<style>
  :global(html.tv-shell body) { background: #000; }
  /* V-alt's own pages under the menu, without the phone's tab bar; hidden while Media is shown. */
  :global(html.tv-shell #app) { padding-top: var(--bar); }
  :global(html.tv-shell .nav) { display: none !important; }
  :global(html.tv-shell[data-tv-part="media"] #app) { display: none; }
  :global(html.tv-shell[data-tv-focus="bar"] #app :focus) { outline: none !important; }
  /* The menu: a capsule of frosted glass floating over the picture, the part shown lit inside it; with the remote on
     it, a white light slides to the part it's on. V-alt's mark on the left, the time on the right. */
  .tv-bar { position: fixed; z-index: 90; inset: 0 0 auto 0; height: var(--bar); display: grid; grid-template-columns: 1fr auto 1fr; align-items: center; padding: 0 var(--tv-x);
    font-family: var(--sans); color: #fff; pointer-events: none;
    transition: opacity .4s var(--tv-ease), transform .4s var(--tv-ease); }
  .tv-mark { font-size: 1.6vw; font-weight: 800; letter-spacing: -.04em; color: #fff; text-shadow: 0 .2vh 1.2vh rgba(0, 0, 0, .45); }
  .tv-side { justify-self: end; font-size: 1.25vw; font-weight: 500; letter-spacing: -.01em; font-variant-numeric: tabular-nums; color: rgba(255, 255, 255, .9); text-shadow: 0 .2vh 1.2vh rgba(0, 0, 0, .45); }
  .tv-menu { position: relative; display: flex; align-items: center; gap: .2vw; padding: .7vh .45vw; border-radius: 99vw;
    background: var(--tv-glass); backdrop-filter: blur(22px) saturate(1.7); -webkit-backdrop-filter: blur(22px) saturate(1.7);
    box-shadow: inset 0 0 0 1px rgba(255, 255, 255, .09), inset 0 1px 0 rgba(255, 255, 255, .12), 0 1.4vh 4vh rgba(0, 0, 0, .4); }
  .tv-glide { position: absolute; left: 0; top: 50%; height: 5.6vh; margin-top: -2.8vh; border-radius: 99vw; background: rgba(255, 255, 255, .16);
    transition: transform .36s var(--tv-ease), width .36s var(--tv-ease), background .2s, box-shadow .2s; }
  .tv-glide.solid { background: #fff; box-shadow: 0 .8vh 2.4vh rgba(0, 0, 0, .35); }
  .tv-pill { position: relative; display: inline-flex; align-items: center; justify-content: center; height: 5.6vh; padding: 0 1.5vw; border-radius: 99vw;
    font-size: 1.2vw; font-weight: 600; letter-spacing: -.01em; color: rgba(255, 255, 255, .62); transition: color .2s; white-space: nowrap; }
  .tv-pill.icon { padding: 0 1.15vw; }
  .tv-pill :global(svg) { width: 1.4vw; height: 1.4vw; stroke-width: 2.3; }
  .tv-pill.here { color: #fff; }
  .tv-pill.on { color: #000; }
  .tv-sep { width: 1px; height: 2.4vh; margin: 0 .5vw; background: rgba(255, 255, 255, .18); }
</style>
