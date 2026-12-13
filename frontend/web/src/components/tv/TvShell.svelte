<script>
  // V-alt on a TV, laid out as a TV app: a short menu across the top (where you are, lit), V-alt on the left and
  // the time on the right; below it the part chosen. Search, Home and Films & Series are the cinematic Media screens;
  // Photos is the gallery as rows of months; House and NAS are made for the TV too (the NAS a board to read; changing it is the phone's). Up from the top of a screen
  // reaches the menu; Back does too. Sizes and the look of where the remote is are tv.css's, for every TV screen.
  import { onMount, tick } from "svelte";
  import { fromApp } from "../../helpers/app.js";
  import Icon from "../common/Icon.svelte";
  import TvMedia from "./TvMedia.svelte";
  import TvPhotos from "./TvPhotos.svelte";
  import TvHouse from "./TvHouse.svelte";
  import TvNas from "./TvNas.svelte";
  import TvAmbient from "./TvAmbient.svelte";
  import { navigate } from "../../helpers/router.svelte.js";
  import { ui } from "../../helpers/data.svelte.js";
  import "./tv.css";
  import { restoreAfterFilm } from "../../helpers/moviemode.js";

  // My List is a row of Home; documents don't belong on a TV, so Files isn't here.
  const ITEMS = [
    { id: "search", label: "Search", icon: "search", media: "search" },
    { id: "media", label: "Home", media: "all" },
    { id: "library", label: "Films & Series", media: "library" },
    { id: "photos", label: "Photos", photos: true },
    { id: "home", label: "House", house: true, owner: true, gap: true },
    { id: "nas", label: "NAS", nas: true, owner: true },
  ];
  const items = $derived(ITEMS.filter((x) => !x.owner || ui.me?.role !== "member"));
  const HOME = 1;

  // Left alone for a few minutes (nothing pressed, no slideshow showing), V-alt shows your photos and the time; any
  // button brings it back, without doing anything else.
  const IDLE = +localStorage.getItem("valt-tv-idle") || 3 * 60 * 1000; // the wait can be set shorter, for testing
  let ambient = $state(false);
  let lastKey = Date.now();
  const woke = () => { lastKey = Date.now(); };
  // Heard before the screens' own keys (they're set up after this, and stop the key once they've used it).
  window.addEventListener("keydown", woke, true);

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

  function onKey(ev) {
    if (ambient) { ev.preventDefault(); ev.stopImmediatePropagation(); ambient = false; return; }
    if (!onBar) return;
    const k = ev.key;
    if (!["ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight", "Enter", " "].includes(k)) return;
    ev.preventDefault();
    ev.stopImmediatePropagation();
    if (k === "ArrowLeft") barAt = Math.max(0, barAt - 1);
    else if (k === "ArrowRight") barAt = Math.min(items.length - 1, barAt + 1);
    else if (k === "ArrowDown" || k === "Enter" || k === " ") enter();
  }

  // Back: a sheet open in a page closes; a title open closes; a page deeper than its top goes up a level; then the
  // remote goes to the menu; from the menu, Home; from Home's menu, out of V-alt.
  const pageBack = fromApp("Back", () => {
    woke();
    if (ambient) { ambient = false; return true; }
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
      if (!ambient && !document.hidden && Date.now() - lastKey > IDLE && !document.querySelector(".tp-viewer")) ambient = true;
    }, Math.min(15000, IDLE));
    window.addEventListener("vault-resumed", woke);
    window.addEventListener("keydown", onKey, true);
    const up = () => toBar();
    window.addEventListener("tv-up-edge", up);
    // Back from the player: the lights Movie mode dimmed come back.
    window.addEventListener("vault-resumed", restoreAfterFilm);
    return () => { clearInterval(ticker); window.removeEventListener("keydown", onKey, true); window.removeEventListener("tv-up-edge", up); window.removeEventListener("vault-resumed", restoreAfterFilm); window.removeEventListener("keydown", woke, true); window.removeEventListener("vault-resumed", woke); };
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

{#if ambient}<TvAmbient />{/if}

{#if current?.media}
  <TvMedia bind:this={media} filter={current.media} active={!onBar && !ambient} onEdge={toBar} />
{:else if current?.photos}
  <TvPhotos bind:this={media} active={!onBar && !ambient} onEdge={toBar} />
{:else if current?.house}
  <TvHouse bind:this={media} active={!onBar && !ambient} onEdge={toBar} />
{:else if current?.nas}
  <TvNas bind:this={media} active={!onBar && !ambient} onEdge={toBar} />
{/if}

<style>
  :global(html.tv-shell body) { background: #000; }
  /* V-alt's own pages under the menu, without the phone's tab bar; hidden while Media is shown. */
  :global(html.tv-shell #app) { padding-top: var(--bar); }
  :global(html.tv-shell .nav) { display: none !important; }
  :global(html.tv-shell[data-tv-part="media"] #app) { display: none; }
  :global(html.tv-shell[data-tv-focus="bar"] #app :focus) { outline: none !important; }
  .tv-bar { position: fixed; z-index: 90; inset: 0 0 auto 0; height: var(--bar); display: grid; grid-template-columns: 1fr auto 1fr; align-items: center; padding: 0 var(--tv-x);
    font-family: var(--sans); color: #fff; background: linear-gradient(rgba(0, 0, 0, .6), rgba(0, 0, 0, 0)); pointer-events: none; }
  .tv-mark { font-size: 1.6vw; font-weight: 800; letter-spacing: -.03em; color: #fff; }
  .tv-side { justify-self: end; font-size: var(--tv-small); font-weight: 600; font-variant-numeric: tabular-nums; color: rgba(255, 255, 255, .85); }
  .tv-menu { position: relative; display: flex; align-items: center; gap: .4vw; }
  .tv-glide { position: absolute; left: 0; top: 50%; height: 5.4vh; margin-top: -2.7vh; border-radius: 99vw; background: rgba(255, 255, 255, .14);
    transition: transform .32s var(--tv-ease), width .32s var(--tv-ease), background .2s; }
  .tv-glide.solid { background: #fff; box-shadow: 0 1vh 3vh rgba(0, 0, 0, .45); }
  .tv-pill { position: relative; display: inline-flex; align-items: center; justify-content: center; height: 5.4vh; padding: 0 1.4vw; border-radius: 99vw;
    font-size: var(--tv-small); font-weight: 600; color: rgba(255, 255, 255, .72); transition: color .15s; white-space: nowrap; }
  .tv-pill.icon { padding: 0 1.1vw; }
  .tv-pill :global(svg) { width: 1.45vw; height: 1.45vw; stroke-width: 2.2; }
  .tv-pill.here { color: #fff; }
  .tv-pill.on { color: #000; }
  .tv-sep { width: 1px; height: 2.6vh; margin: 0 .7vw; background: rgba(255, 255, 255, .25); }
  .tv-bar:not(.active) .tv-pill:not(.here) { color: rgba(255, 255, 255, .55); }
</style>
