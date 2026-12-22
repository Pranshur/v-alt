<script>
  // The Queue: what's downloading to the NAS and what's being converted, each in the order it'll be done, for
  // everyone with the library (it's shared, so anyone may arrange it). The one running sits on top with its
  // progress; the rest are dragged by their handle or moved from their menu (Top, Up, Down), held or taken off.
  // Downloads go one at a time (the add-on sets it); a stuck one is skipped by the torrent app and tried again.
  import Icon from "../common/Icon.svelte";
  import Empty from "../common/Empty.svelte";
  import { every, failed, get, goBack, openLayer, post, toast, ui } from "../../helpers/state.svelte.js";
  import { askConfirm } from "../../helpers/state.svelte.js";
  import { bytes, describe, downloadQueue, lookUp, moved, timeLeft, tmdbKey } from "../../helpers/logic.js";

  let tab = $state(location.hash.includes("converting") ? "conv" : "dl");
  let torrents = $state(null);
  let conv = $state(null);
  let problem = $state("");

  async function refresh() {
    const asks = [];
    if (ui.me?.downloads) asks.push(get("api/torrents").then((d) => (torrents = d.torrents || [])).catch((err) => { torrents ??= []; problem = err.message; }));
    else torrents = [];
    asks.push(get("api/everywhere/queue").then((d) => (conv = d)).catch(() => (conv ??= { items: [] })));
    await Promise.all(asks);
  }
  refresh();
  $effect(() => every(3000, () => { if (!drag) refresh(); }));

  // Names and posters: a download by its release name, a conversion by its file's name.
  const nameOf = (raw) => {
    const d = describe(raw.split("/").pop());
    return { title: d.title, ep: d.ep, kind: d.series ? "tv" : "movie", year: d.year || "" };
  };
  let posters = $state({});
  $effect(() => {
    const names = [...(torrents || []).map((t) => t.name), ...(conv?.items || []).map((c) => c.path), conv?.now?.path, ...(conv?.helpers || []).map((h) => h.path)].filter(Boolean);
    tmdbKey().then((key) => {
      if (!key) return;
      for (const n of names) {
        const g = nameOf(n);
        const k = g.kind + ":" + g.title;
        if (k in posters) continue;
        posters[k] = "";
        lookUp(g, key).then((info) => (posters[k] = info?.poster || "")).catch(() => {});
      }
    });
  });
  const posterOf = (raw) => { const g = nameOf(raw); return posters[g.kind + ":" + g.title] || ""; };
  const label = (raw) => { const g = nameOf(raw); return g.ep ? `${g.title} · ${g.ep}` : g.title; };

  // ---- Downloading ----
  const dlAll = $derived(downloadQueue(torrents || []));
  const dlNow = $derived(dlAll[0]?.status === 4 ? dlAll[0] : null);
  const dlNext = $derived(dlNow ? dlAll.slice(1) : dlAll);
  const dlKind = (t) => (t.kind === "tv" ? "Series" : "Film");
  const dlNote = (t) => {
    if (t.error) return "Stuck · " + t.error;
    if (t.status === 0) return "Paused";
    if (t.stalled) return "Stuck · skipped";
    return "";
  };
  const dlDo = (t, action, to) => post("api/torrents/queue", { id: t.id, action, to }).then(refresh).catch(failed);
  // Up next, moved: a place there is the torrent app's own position of the one in it (Top: next after the one
  // downloading, never in its stead).
  const dlAct = (t, action) => {
    const i = dlNext.indexOf(t);
    const at = { top: 0, up: i - 1, down: i + 1 }[action];
    return at === undefined ? dlDo(t, action) : dlDo(t, "place", dlNext[at].queue);
  };

  // ---- Converting ----
  const cvItems = $derived(conv?.items || []);
  const cvNow = $derived([
    ...(conv?.now ? [{ path: conv.now.path, done: conv.now.done, where: "NAS", paused: conv.now.paused }] : []),
    ...(conv?.helpers || []).map((h) => ({ path: h.path, done: h.done, where: h.device ? `${h.device}` : "A phone", paused: h.paused })),
  ]);
  const cvDo = (c, action, to) => post("api/everywhere/queue", { path: c.path, action, to }).then(refresh).catch(failed);
  const cvNote = (c) => (c.paused ? "Paused" : c.where === "phone" ? "On a phone" : c.how === "auto" ? "Tonight" : "NAS");

  // A row's menu: moving, holding, taking off.
  function menu(list, i, name, act, moves = true) {
    const it = list[i];
    const held = it.paused ?? it.status === 0;
    openLayer("sheet", {
      title: name,
      items: [
        ...(moves && i > 0 ? [{ icon: "top", label: "Top", run: () => act(it, "top") }, { icon: "up", label: "Up", run: () => act(it, "up") }] : []),
        ...(moves && i < list.length - 1 ? [{ icon: "down", label: "Down", run: () => act(it, "down") }] : []),
        { icon: held ? "resume" : "pause", label: held ? "Resume" : "Pause", run: () => act(it, held ? "resume" : "pause") },
        { icon: "close", label: "Remove", danger: true, next: () => askConfirm({
          title: `Remove ${name}?`, action: "Remove",
          text: act === cvDo ? "It comes off the queue. The film stays as it is." : "The download stops and what came so far is deleted.",
          run: () => act(it, "remove").then(() => toast("Removed")),
        }) },
      ],
    });
  }

  // Dragging by the handle: the row follows the finger, the others make room; let go to place it.
  let drag = $state(null); // { list, from, to, dy, h }
  function grab(e, list, i, place) {
    const row = e.currentTarget.closest(".q-row");
    const h = row.getBoundingClientRect().height;
    const grip = e.currentTarget;
    const y0 = e.clientY;
    drag = { list, from: i, to: i, dy: 0, h };
    grip.setPointerCapture(e.pointerId);
    const move = (ev) => {
      drag.dy = ev.clientY - y0;
      drag.to = Math.max(0, Math.min(list.length - 1, i + Math.round(drag.dy / h)));
    };
    const end = () => {
      grip.removeEventListener("pointermove", move);
      const { from, to } = drag;
      drag = null;
      if (to !== from) {
        if (list === "conv") conv = { ...conv, items: moved(cvItems, from, to) };
        place(to);
      }
    };
    grip.addEventListener("pointermove", move);
    grip.addEventListener("pointerup", end, { once: true });
    grip.addEventListener("pointercancel", end, { once: true });
  }
  const shift = (list, k) => {
    if (!drag || drag.list !== list) return "";
    if (k === drag.from) return `translateY(${drag.dy}px)`;
    if (drag.from < drag.to && k > drag.from && k <= drag.to) return `translateY(${-drag.h}px)`;
    if (drag.to < drag.from && k >= drag.to && k < drag.from) return `translateY(${drag.h}px)`;
    return "";
  };
</script>

<header class="top">
  <button class="square" aria-label="Back" onclick={goBack}><Icon name="back" /></button>
  <div class="top-title"><h1>Queue</h1></div>
</header>

<div class="seg q-seg" role="tablist">
  <button role="tab" aria-selected={tab === "dl"} onclick={() => (tab = "dl")}>Downloading <i>{dlAll.length}</i></button>
  <button role="tab" aria-selected={tab === "conv"} onclick={() => (tab = "conv")}>Converting <i>{cvItems.length + cvNow.length}</i></button>
</div>

{#if tab === "dl"}
  {#if torrents === null}
    <p class="readout q-empty">Loading…</p>
  {:else if !dlAll.length}
    <Empty glyph="download" title="Nothing downloading" text={problem || "New downloads join the end of the queue."} />
  {:else}
    {#if dlNow}
      {@const pct = Math.floor(dlNow.progress * 100)}
      <section class="q-now">
        <span class="q-pst">{#if posterOf(dlNow.name)}<img src={posterOf(dlNow.name)} alt="" />{/if}</span>
        <div class="q-body">
          <b class="q-name">{label(dlNow.name)}</b>
          <span class="q-sub">{dlKind(dlNow)}{dlNow.size ? ` · ${bytes(dlNow.size)}` : ""}</span>
          <span class="q-bar"><i style:width="{Math.max(2, pct)}%"></i></span>
          <span class="q-sub">{[`${pct}%`, dlNow.down ? `${bytes(dlNow.down)}/s` : "", timeLeft(dlNow.eta)].filter(Boolean).join(" · ")}</span>
          <span class="q-acts">
            <button onclick={() => dlDo(dlNow, "pause")}><Icon name="pause" />Pause</button>
            <button onclick={() => menu([dlNow], 0, label(dlNow.name), dlDo, false)}><Icon name="more" />More</button>
          </span>
        </div>
      </section>
    {/if}
    {#if dlNext.length}
      <h2 class="q-head">Up next <span>Hold <Icon name="grip" /> to drag</span></h2>
      <div class="q-list">
        {#each dlNext as t, i (t.id)}
          <div class="q-row" class:lifted={drag?.list === "dl" && drag.from === i} class:held={t.status === 0} style:transform={shift("dl", i)}>
            <button class="q-main" onclick={() => menu(dlNext, i, label(t.name), dlAct)}>
              <span class="q-n">{i + 1}</span>
              <span class="q-pst small">{#if posterOf(t.name)}<img src={posterOf(t.name)} alt="" />{/if}</span>
              <span class="q-body">
                <b class="q-name">{label(t.name)}{#if dlNote(t)}<em class="q-chip">{dlNote(t)}</em>{/if}</b>
                <span class="q-sub">{dlKind(t)}{t.size ? ` · ${bytes(t.size)}` : ""}{t.progress > 0 ? ` · ${Math.floor(t.progress * 100)}%` : ""}</span>
              </span>
            </button>
            <button class="q-grip" aria-label="Drag to move" onpointerdown={(e) => { const places = dlNext.map((x) => x.queue); grab(e, "dl", i, (to) => dlDo(t, "place", places[to])); }}><Icon name="grip" /></button>
          </div>
        {/each}
      </div>
    {/if}
  {/if}
{:else}
  {#if conv === null}
    <p class="readout q-empty">Loading…</p>
  {:else if !cvItems.length && !cvNow.length}
    <Empty glyph="video" title="Nothing to convert" text="Everything plays everywhere." />
  {:else}
    {#each cvNow as c (c.path + c.where)}
      {@const pct = Math.floor((c.done || 0) * 100)}
      <section class="q-now">
        <span class="q-pst">{#if posterOf(c.path)}<img src={posterOf(c.path)} alt="" />{/if}</span>
        <div class="q-body">
          <b class="q-name">{label(c.path)}</b>
          <span class="q-sub">{c.where === "NAS" ? "On the NAS" : `On ${c.where}`}{c.paused ? " · waiting" : ""}</span>
          <span class="q-bar"><i style:width="{Math.max(2, pct)}%"></i></span>
          <span class="q-sub">{pct}%</span>
        </div>
      </section>
    {/each}
    {#if cvItems.length}
      <h2 class="q-head">Up next <span>Hold <Icon name="grip" /> to drag</span></h2>
      <div class="q-list">
        {#each cvItems as c, i (c.path)}
          <div class="q-row" class:lifted={drag?.list === "conv" && drag.from === i} class:held={c.paused} style:transform={shift("conv", i)}>
            <button class="q-main" onclick={() => menu(cvItems, i, label(c.path), cvDo)}>
              <span class="q-n">{i + 1}</span>
              <span class="q-pst small">{#if posterOf(c.path)}<img src={posterOf(c.path)} alt="" />{/if}</span>
              <span class="q-body">
                <b class="q-name">{label(c.path)}{#if c.paused}<em class="q-chip">Paused</em>{/if}</b>
                <span class="q-sub">{cvNote(c)}</span>
              </span>
            </button>
            <button class="q-grip" aria-label="Drag to move" onpointerdown={(e) => grab(e, "conv", i, (to) => cvDo(c, "place", to))}><Icon name="grip" /></button>
          </div>
        {/each}
      </div>
    {/if}
  {/if}
{/if}

<style>
  .q-seg { margin: 4px 16px 16px; }
  .q-seg button { flex: 1; }
  .q-seg i { font-style: normal; opacity: .55; font-weight: 500; margin-left: 3px; }
  .q-empty { padding: 24px 20px; }
  .q-now { display: flex; gap: 12px; margin: 0 16px 14px; padding: 14px; border-radius: 22px; background: rgba(255, 255, 255, .06); box-shadow: var(--sheen); }
  .q-pst { flex: none; width: 46px; height: 68px; border-radius: 8px; overflow: hidden; background: linear-gradient(160deg, rgba(255, 255, 255, .14), rgba(255, 255, 255, .04)); }
  .q-pst.small { width: 34px; height: 50px; border-radius: 6px; }
  .q-pst img { width: 100%; height: 100%; object-fit: cover; display: block; }
  .q-body { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 2px; }
  .q-name { font-size: 15px; font-weight: 600; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .q-sub { font-size: 12.5px; color: var(--muted); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .q-bar { height: 4px; border-radius: 4px; background: rgba(255, 255, 255, .12); margin: 8px 0 4px; overflow: hidden; }
  .q-bar i { display: block; height: 100%; background: #fff; border-radius: 4px; transition: width .6s; }
  .q-acts { display: flex; gap: 18px; margin-top: 8px; }
  .q-acts button { display: flex; align-items: center; gap: 5px; font-size: 13px; color: var(--text); }
  .q-acts :global(svg) { width: 15px; height: 15px; }
  .q-head { display: flex; justify-content: space-between; align-items: baseline; margin: 6px 20px 8px; font-size: 15px; font-weight: 650; }
  .q-head span { font-size: 12.5px; font-weight: 400; color: var(--muted); display: flex; align-items: center; gap: 4px; }
  .q-head :global(svg) { width: 13px; height: 13px; }
  .q-list { margin: 0 16px 120px; border-radius: 22px; background: rgba(255, 255, 255, .04); box-shadow: var(--sheen); }
  .q-row { position: relative; display: flex; align-items: center; border-bottom: 1px solid rgba(255, 255, 255, .06); transition: transform .18s; background: transparent; }
  .q-row:last-child { border-bottom: 0; }
  .q-row.lifted { z-index: 2; transition: none; background: rgba(60, 60, 64, .96); border-radius: 14px; box-shadow: 0 10px 30px rgba(0, 0, 0, .6); }
  .q-row.held .q-name { color: var(--muted); }
  .q-main { flex: 1; min-width: 0; display: flex; align-items: center; gap: 12px; padding: 10px 0 10px 12px; text-align: left; }
  .q-n { width: 16px; flex: none; text-align: center; font-size: 12px; color: var(--muted); }
  .q-row .q-name { font-size: 14px; }
  .q-chip { font-style: normal; font-size: 11px; font-weight: 500; color: var(--muted); border: 1px solid rgba(255, 255, 255, .14); border-radius: 999px; padding: 1px 7px; margin-left: 6px; }
  .q-grip { flex: none; width: 44px; height: 56px; display: grid; place-items: center; color: var(--muted); touch-action: none; cursor: grab; }
  .q-grip :global(svg) { width: 18px; height: 18px; }
</style>
