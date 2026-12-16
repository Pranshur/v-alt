<script>
  // Photos follow your finger: swipe sideways for the next, pull down to close, pinch or double-tap to zoom.
  import { inLibrary } from "../../helpers/logic.js";
  import { onMount } from "svelte";
  import Icon from "../common/Icon.svelte";
  import DocView from "./DocView.svelte";
  import Player from "../media/Player.svelte";
  import { bytes, canThumb, fileURL, get, thumbURL } from "../../helpers/state.svelte.js";
  import { moveToTrash, saveFile, setStar, showInfo, vlcLink } from "../../helpers/state.svelte.js";
  import { closeLayer, openLayer } from "../../helpers/state.svelte.js";

  let { items: initial, index, flying = false } = $props();
  // svelte-ignore state_referenced_locally
  let items = $state(initial);
  // svelte-ignore state_referenced_locally
  let i = $state(index);
  let dx = $state(0);
  let dy = $state(0);
  let sliding = $state(false);
  let zooming = $state(false);
  let scale = $state(1), tx = $state(0), ty = $state(0);
  let bare = $state(false);
  let box = $state();
  let broken = $state({});
  const fromLibrary = (e) => inLibrary(e.path);

  const flight = { done: false };
  // The first photo carries the name the transition uses, for one moment, so it lands in the right place.
  function hero(node, on) {
    if (on) {
      flight.done = true;
      node.style.viewTransitionName = "hero";
      setTimeout(() => { node.style.viewTransitionName = ""; }, 420);
    }
  }
  const current = $derived(items[i]);
  // Each video's subtitles, looked up as it comes on screen; the first, in the preferred language, is on.
  let subs = $state({});
  $effect(() => {
    const e = current;
    if (e?.kind !== "video" || e.path in subs) return;
    subs[e.path] = [];
    get(`api/subtitles?path=${encodeURIComponent(e.path)}`).then((d) => (subs[e.path] = d.subs || [])).catch(() => {});
  });
  const near = $derived([i - 1, i, i + 1].filter((n) => n >= 0 && n < items.length));
  const isPhoto = (e) => e?.kind === "image" && canThumb(e.name);
  const isDoc = (e) => e?.kind === "pdf" || e?.kind === "text";
  // A video has its own player, with its own controls; the photo bar and arrows step aside for it.
  const watching = $derived(current?.kind === "video" && !broken[current.path]);
  const android = /Android/i.test(navigator.userAgent);
  async function toggleStar() { const e = current; await setStar([e], !e.star); items[items.indexOf(e)] = { ...e, star: !e.star }; }
  const playsHere = (e) => /\.(jpe?g|png|gif|webp|bmp)$/i.test(e.name);
  const bgOpacity = $derived(Math.max(0, 1 - dy / 420));

  const points = new Map();
  let mode = null, startX = 0, startY = 0, startT = 0, lastTap = 0, tapTimer, pinch = null, panFrom = null;

  // Originals are loaded only once someone zooms, and kept for this visit.
  let sharp = $state({});
  function setZoom(s, x, y, animate = false) {
    const w = box.clientWidth, h = box.clientHeight;
    s = Math.min(8, Math.max(1, s));
    x = Math.min(0, Math.max(w - w * s, x));
    y = Math.min(0, Math.max(h - h * s, y));
    zooming = animate;
    scale = s; tx = x; ty = y;
    if (s > 1.15 && current && isPhoto(current) && !sharp[current.path]) sharp[current.path] = true;
  }
  const resetZoom = (animate) => { zooming = !!animate; scale = 1; tx = 0; ty = 0; };

  function move(by) {
    const next = i + by;
    if (next < 0 || next >= items.length) { sliding = true; dx = 0; return; }
    sliding = true;
    dx = -by * box.clientWidth;
    setTimeout(() => { sliding = false; i = next; dx = 0; resetZoom(); }, 280);
  }
  const step = (by) => { if (!sliding && !(by < 0 && i === 0) && !(by > 0 && i === items.length - 1)) move(by); };

  function down(ev) {
    if (isDoc(current) && ev.target.closest(".doc")) return;
    if (ev.target.closest("video, audio, a, button, .player")) return;
    box.setPointerCapture?.(ev.pointerId);
    points.set(ev.pointerId, [ev.clientX, ev.clientY]);
    sliding = false; zooming = false;
    if (points.size === 1) {
      mode = null;
      startX = ev.clientX; startY = ev.clientY; startT = performance.now();
      panFrom = [tx, ty];
    } else if (points.size === 2) {
      const [a, b] = [...points.values()];
      mode = "pinch";
      pinch = { d: Math.hypot(a[0] - b[0], a[1] - b[1]), s: scale, x: tx, y: ty, cx: (a[0] + b[0]) / 2, cy: (a[1] + b[1]) / 2 };
      dx = 0; dy = 0;
    }
  }

  function moved(ev) {
    if (!points.has(ev.pointerId)) return;
    points.set(ev.pointerId, [ev.clientX, ev.clientY]);
    if (mode === "pinch" && points.size >= 2) {
      const [a, b] = [...points.values()];
      const s = Math.min(8, Math.max(1, pinch.s * (Math.hypot(a[0] - b[0], a[1] - b[1]) / pinch.d)));
      const cx = (a[0] + b[0]) / 2, cy = (a[1] + b[1]) / 2;
      const k = s / pinch.s;
      setZoom(s, cx - (pinch.cx - pinch.x) * k, cy - (pinch.cy - pinch.y) * k);
      return;
    }
    const mx = ev.clientX - startX, my = ev.clientY - startY;
    if (!mode && Math.hypot(mx, my) > 8) {
      if (scale > 1.02) mode = "pan";
      else if (Math.abs(mx) > Math.abs(my)) mode = "swipe";
      else if (my > 0) mode = "dismiss";
      else mode = "none";
    }
    if (mode === "pan") setZoom(scale, panFrom[0] + mx, panFrom[1] + my);
    else if (mode === "swipe") {
      const atEdge = (mx > 0 && i === 0) || (mx < 0 && i === items.length - 1);
      dx = atEdge ? mx * 0.3 : mx;
    } else if (mode === "dismiss") dy = my;
  }

  function up(ev) {
    if (!points.has(ev.pointerId)) return;
    points.delete(ev.pointerId);
    if (mode === "pinch") {
      if (points.size === 1) { const [p] = [...points.values()]; startX = p[0]; startY = p[1]; panFrom = [tx, ty]; mode = "pan"; }
      else if (scale < 1.05) resetZoom(true);
      return;
    }
    if (points.size) return;
    const mx = ev.clientX - startX, my = ev.clientY - startY;
    const dt = performance.now() - startT;
    if (mode === "swipe") {
      const fast = Math.abs(mx) / dt > 0.45 && Math.abs(mx) > 30;
      if (Math.abs(mx) > box.clientWidth * 0.22 || fast) move(mx < 0 ? 1 : -1);
      else { sliding = true; dx = 0; }
    } else if (mode === "dismiss") {
      if (my > 110 || my / dt > 0.6) { closeLayer(); return; }
      sliding = true; dy = 0;
    } else if (!mode && dt < 300) {
      const now = performance.now();
      clearTimeout(tapTimer);
      if (now - lastTap < 280 && isPhoto(current)) {
        lastTap = 0;
        if (scale > 1.02) resetZoom(true);
        else {
          const r = box.getBoundingClientRect();
          const px = ev.clientX - r.left, py = ev.clientY - r.top;
          setZoom(2.5, px - px * 2.5, py - py * 2.5, true);
        }
      } else {
        lastTap = now;
        tapTimer = setTimeout(() => { bare = !bare; }, 280);
      }
    }
    mode = null;
  }

  // Trackpad pinch arrives as ctrl+wheel; a mouse wheel zooms too. Both zoom around the pointer.
  function wheel(ev) {
    if (!isPhoto(current)) return;
    ev.preventDefault();
    const r = box.getBoundingClientRect();
    const px = ev.clientX - r.left, py = ev.clientY - r.top;
    const s = Math.min(8, Math.max(1, scale * Math.exp(-ev.deltaY * (ev.ctrlKey ? 0.01 : 0.002))));
    const k = s / scale;
    if (s < 1.02) resetZoom(); else setZoom(s, px - (px - tx) * k, py - (py - ty) * k);
  }
  function zoomBy(f) {
    if (!isPhoto(current)) return;
    const w = box.clientWidth / 2, h = box.clientHeight / 2;
    const s = Math.min(8, Math.max(1, scale * f));
    if (s < 1.02) resetZoom(true); else setZoom(s, w - (w - tx) * (s / scale), h - (h - ty) * (s / scale), true);
  }

  function cancel(ev) {
    points.delete(ev.pointerId);
    if (!points.size) { sliding = true; dx = 0; dy = 0; mode = null; }
  }

  async function remove() {
    const e = current;
    try {
      await moveToTrash(e);
      items.splice(items.indexOf(e), 1);
      if (!items.length) { closeLayer(); return; }
      if (i >= items.length) i = items.length - 1;
      resetZoom();
    } catch { /* already reported */ }
  }

  onMount(() => {
    document.body.style.overflow = "hidden";
    const key = (ev) => {
      if (document.querySelector(".scrim")) return;
      if (ev.key === "ArrowLeft") step(-1);
      else if (ev.key === "ArrowRight") step(1);
      else if (ev.key === "+" || ev.key === "=") zoomBy(1.6);
      else if (ev.key === "-") zoomBy(1 / 1.6);
      else if (ev.key === "0") resetZoom(true);
    };
    document.addEventListener("keydown", key);
    box.addEventListener("wheel", wheel, { passive: false });
    return () => { document.body.style.overflow = ""; document.removeEventListener("keydown", key); box?.removeEventListener("wheel", wheel); clearTimeout(tapTimer); };
  });
  // A personal video's file choices, kept in a menu so the player stays clear.
  function videoMenu() {
    const e = current;
    openLayer("sheet", {
      title: e.name,
      items: [
        { icon: e.star ? "star-on" : "star", label: e.star ? "Remove star" : "Star", run: toggleStar },
        { icon: "info", label: "Info", run: () => showInfo(e) },
        { icon: "download", label: "Download", run: () => saveFile(e) },
        { icon: "trash", label: "Move to Trash", danger: true, run: remove },
      ],
    });
  }
</script>

<!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
<div class="viewer" class:reading={isDoc(current)} bind:this={box} role="dialog" tabindex="-1" aria-modal="true" aria-label="Viewer"
  onpointerdown={down} onpointermove={moved} onpointerup={up} onpointercancel={cancel}>
  <div class="viewer-bg" style:opacity={bgOpacity}></div>
  <div class="viewer-bar" class:hidden={bare || dy > 8 || watching}>
    <button class="round" aria-label="Close" onclick={() => closeLayer()}><Icon name="close" /></button>
    <div class="viewer-title">
      {current?.name}
      <span class="viewer-count">{items.length > 1 ? `${String(i + 1).padStart(3, "0")} / ${String(items.length).padStart(3, "0")}` : ""}{current ? `${items.length > 1 ? " · " : ""}${bytes(current.size)}` : ""}</span>
    </div>
    <button class="round" class:lit={current?.star} aria-label={current?.star ? "Remove star" : "Star"} onclick={toggleStar}><Icon name={current?.star ? "star-on" : "star"} /></button>
    <button class="round" aria-label="Info" onclick={() => showInfo(current)}><Icon name="info" /></button>
    <button class="round" aria-label="Download" onclick={() => saveFile(current)}><Icon name="download" /></button>
    <button class="round" aria-label="Move to Trash" onclick={remove}><Icon name="trash" /></button>
  </div>
  <div class="hud" class:hidden={bare || dy > 8 || scale > 1.02 || watching} aria-hidden="true"><i></i><i></i><i></i><i></i></div>
  <div class="track" class:animate={sliding} style:transform="translate3d({dx}px, {dy}px, 0) scale({1 - Math.min(dy, 400) / 1600})">
    {#each near as n (items[n].path)}
      {@const e = items[n]}
      <div class="slide" class:current={n === i} style:left="{(n - i) * 100}%">
        {#if e.kind === "image" && playsHere(e) && !broken[e.path]}
          <div class="zoomer" data-shown={e.path} use:hero={n === i && flying && !flight.done} class:animate={zooming} style:transform={n === i ? `translate3d(${tx}px, ${ty}px, 0) scale(${scale})` : "none"}>
            {#if isPhoto(e)}
              <img src={thumbURL(e.path, e.mtime)} alt="" />
              <img src={thumbURL(e.path, e.mtime, "l")} alt={e.name} onerror={(ev) => ev.target.remove()} />
              <!-- Zoomed in, the original takes over so there is real detail to see, not an enlarged preview. -->
              {#if sharp[e.path]}<img class="original" src={fileURL(e)} alt="" onload={(ev) => ev.target.classList.add("ready")} onerror={(ev) => ev.target.remove()} />{/if}
            {:else}
              <img src={fileURL(e)} alt={e.name} onerror={() => (broken[e.path] = true)} />
            {/if}
          </div>
        {:else if (e.kind === "video" || e.kind === "audio") && !broken[e.path]}
          {#if n === i}
            {#if e.kind === "video"}
              <Player entry={e} subs={subs[e.path] || []} onclose={() => closeLayer()} onmore={fromLibrary(e) ? null : videoMenu} />
            {:else}
              <audio class="audio" src={fileURL(e)} controls preload="metadata" onerror={() => (broken[e.path] = true)}></audio>
            {/if}
          {/if}
        {:else if isDoc(e) && !broken[e.path]}
          {#if n === i}<DocView entry={e} />{/if}
        {:else}
          <div class="note">
            <div>{e.kind === "video" ? "This video's format can't play in the browser." : "This format can't open in the browser."}</div>
            <div class="note-actions">
              {#if e.kind === "video" && android}<a class="pill primary" href={vlcLink(e)}>Open in VLC</a>{/if}
              <a class="pill" class:primary={!(e.kind === "video" && android)} href={fileURL(e, true)} download={e.name}>Download</a>
            </div>
          </div>
        {/if}
      </div>
    {/each}
  </div>
  {#if items.length > 1 && !watching}
    <button class="side prev" aria-label="Previous" onclick={() => step(-1)}><Icon name="back" /></button>
    <button class="side next" aria-label="Next" onclick={() => step(1)}><Icon name="next" /></button>
  {/if}
</div>
