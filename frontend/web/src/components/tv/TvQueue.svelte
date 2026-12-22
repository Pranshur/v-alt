<script>
  // The Queue on the TV, with the remote alone: what's downloading and what's being converted, side by side, each
  // in the order it'll be done, the one running on top with its progress. Up and down go along a list, left and right
  // between the two; OK on a title opens its actions in a line under it (Top, Up, Down, Pause, Remove), moved along
  // with left and right. Anyone with the library may arrange it, as on the phone (Queue.svelte).
  import { onMount } from "svelte";
  import { fade } from "svelte/transition";
  import { every, failed, get, post, toast, ui } from "../../helpers/state.svelte.js";
  import { bytes, describe, downloadQueue, lookUp, timeLeft, tmdbKey } from "../../helpers/logic.js";

  let { onClose = () => {} } = $props();

  let torrents = $state([]);
  let conv = $state({ items: [] });
  async function refresh() {
    if (ui.me?.downloads) get("api/torrents").then((d) => (torrents = d.torrents || [])).catch(() => {});
    get("api/everywhere/queue").then((d) => (conv = d)).catch(() => {});
  }
  onMount(() => { refresh(); return every(3000, refresh); });

  const nameOf = (raw) => { const d = describe(raw.split("/").pop()); return { title: d.title, ep: d.ep, kind: d.series ? "tv" : "movie", year: d.year || "" }; };
  const label = (raw) => { const g = nameOf(raw); return g.ep ? `${g.title} · ${g.ep}` : g.title; };
  let posters = $state({});
  $effect(() => {
    const names = [...torrents.map((t) => t.name), ...conv.items.map((c) => c.path), conv.now?.path, ...(conv.helpers || []).map((h) => h.path)].filter(Boolean);
    tmdbKey().then((key) => {
      if (!key) return;
      for (const n of names) {
        const g = nameOf(n), k = g.kind + ":" + g.title;
        if (k in posters) continue;
        posters[k] = "";
        lookUp(g, key).then((info) => (posters[k] = info?.poster || "")).catch(() => {});
      }
    });
  });
  const posterOf = (raw) => { const g = nameOf(raw); return posters[g.kind + ":" + g.title] || ""; };

  const dlAll = $derived(downloadQueue(torrents));
  const dlNow = $derived(dlAll[0]?.status === 4 ? dlAll[0] : null);
  const dlNext = $derived(dlNow ? dlAll.slice(1) : dlAll);
  const cvNow = $derived([
    ...(conv.now ? [{ path: conv.now.path, done: conv.now.done, where: "On the NAS" }] : []),
    ...(conv.helpers || []).map((h) => ({ path: h.path, done: h.done, where: `On ${h.device || "a phone"}` })),
  ]);
  const lists = $derived([dlNext, conv.items]);

  // Where the remote is: which list, which title, and (OK pressed) which of its actions.
  let side = $state(0), at = $state(0), act = $state(-1);
  $effect(() => { if (!lists[side].length && lists[1 - side].length) side = 1 - side; });
  $effect(() => { at = Math.min(at, Math.max(0, lists[side].length - 1)); });
  const held = (it) => (side === 0 ? it.status === 0 : it.paused);
  const acts = $derived.by(() => {
    const l = lists[side], it = l[at];
    if (!it) return [];
    return [...(at > 0 ? ["Top", "Up"] : []), ...(at < l.length - 1 ? ["Down"] : []), held(it) ? "Resume" : "Pause", "Remove"];
  });
  async function run(name) {
    const l = lists[side], it = l[at];
    const action = name.toLowerCase();
    try {
      if (side === 0) {
        const to = { top: 0, up: at - 1, down: at + 1 }[action];
        await post("api/torrents/queue", to === undefined ? { id: it.id, action } : { id: it.id, action: "place", to: l[to].queue });
      } else await post("api/everywhere/queue", { path: it.path, action });
      if (action === "top") at = 0; else if (action === "up") at--; else if (action === "down") at++;
      if (action === "remove") toast("Removed");
      act = -1;
      refresh();
    } catch (err) { failed(err); }
  }
  export function key(k) {
    if (act >= 0) {
      if (k === "ArrowLeft") act = Math.max(0, act - 1);
      else if (k === "ArrowRight") act = Math.min(acts.length - 1, act + 1);
      else if (k === "ArrowUp" || k === "ArrowDown") act = -1;
      else run(acts[act]);
      return;
    }
    if (k === "ArrowUp") at = Math.max(0, at - 1);
    else if (k === "ArrowDown") at = Math.min(lists[side].length - 1, at + 1);
    else if ((k === "ArrowLeft" || k === "ArrowRight") && lists[k === "ArrowLeft" ? 0 : 1].length) { side = k === "ArrowLeft" ? 0 : 1; at = Math.min(at, lists[side].length - 1); }
    else if ((k === "Enter" || k === " ") && lists[side][at]) act = 0;
  }
  // Back: the actions close first, then the Queue.
  export function back() {
    if (act >= 0) { act = -1; return true; }
    onClose();
    return true;
  }
</script>

<div class="tvq" transition:fade={{ duration: 180 }}>
  <h1>Queue</h1>
  <div class="tvq-cols">
    {#each [0, 1] as s (s)}
      <section class="tvq-col">
        <h2>{s === 0 ? "Downloading" : "Converting"} <span>{s === 0 ? dlAll.length : conv.items.length + cvNow.length}</span></h2>
        {#if s === 0 && dlNow}
          {@const pct = Math.floor(dlNow.progress * 100)}
          <div class="tvq-now">
            <span class="tvq-pst" style:background-image={posterOf(dlNow.name) ? `url("${posterOf(dlNow.name)}")` : "none"}></span>
            <div><b>{label(dlNow.name)}</b><span class="tvq-bar"><i style:width="{Math.max(2, pct)}%"></i></span>
              <small>{[`${pct}%`, dlNow.down ? `${bytes(dlNow.down)}/s` : "", timeLeft(dlNow.eta)].filter(Boolean).join("  ·  ")}</small></div>
          </div>
        {:else if s === 1}
          {#each cvNow as c (c.path + c.where)}
            <div class="tvq-now">
              <span class="tvq-pst" style:background-image={posterOf(c.path) ? `url("${posterOf(c.path)}")` : "none"}></span>
              <div><b>{label(c.path)}</b><span class="tvq-bar"><i style:width="{Math.max(2, (c.done || 0) * 100)}%"></i></span>
                <small>{c.where}  ·  {Math.floor((c.done || 0) * 100)}%</small></div>
            </div>
          {/each}
        {/if}
        {#each lists[s] as it, i (s === 0 ? it.id : it.path)}
          {@const raw = s === 0 ? it.name : it.path}
          {@const isHeld = s === 0 ? it.status === 0 : it.paused}
          <div class="tvq-row" class:tvq-focus={side === s && at === i} class:held={isHeld}>
            <span class="tvq-n">{i + 1}</span>
            <span class="tvq-pst small" style:background-image={posterOf(raw) ? `url("${posterOf(raw)}")` : "none"}></span>
            <div><b>{label(raw)}</b>
              <small>{s === 0 ? [isHeld ? "Paused" : it.stalled ? "Stuck · skipped" : "", it.size ? bytes(it.size) : ""].filter(Boolean).join("  ·  ") : isHeld ? "Paused" : it.where === "phone" ? "On a phone" : it.how === "auto" ? "Tonight" : "NAS"}</small></div>
          </div>
          {#if side === s && at === i && act >= 0}
            <div class="tvq-acts">{#each acts as a, ai (a)}<b class:on={ai === act} class:red={a === "Remove"}>{a}</b>{/each}</div>
          {/if}
        {:else}
          {#if !(s === 0 ? dlNow : cvNow.length)}<p class="tvq-none">{s === 0 ? "Nothing downloading" : "Nothing to convert"}</p>{/if}
        {/each}
      </section>
    {/each}
  </div>
</div>

<style>
  .tvq { position: fixed; inset: 0; z-index: 40; background: radial-gradient(60% 50% at 25% 10%, rgba(214, 120, 60, .22), transparent 70%), radial-gradient(50% 50% at 80% 5%, rgba(70, 110, 220, .18), transparent 70%), #000; padding: 8.5vw 5vw 4vw; color: #fff; }
  h1 { font-size: 2.4vw; font-weight: 700; margin-bottom: 2.2vw; }
  .tvq-cols { display: grid; grid-template-columns: 1fr 1fr; gap: 3vw; }
  h2 { font-size: 1.7vw; font-weight: 700; margin-bottom: 1.2vw; }
  h2 span { color: rgba(255, 255, 255, .5); font-weight: 500; font-size: 1.3vw; margin-left: .6vw; }
  .tvq-now { display: flex; gap: 1.2vw; padding: 1.2vw; margin-bottom: 1vw; border-radius: 1.6vw; background: rgba(255, 255, 255, .07); box-shadow: inset 0 0 0 1px rgba(255, 255, 255, .1); }
  .tvq-now > div { flex: 1; min-width: 0; }
  .tvq-pst { flex: none; width: 4.2vw; height: 6.2vw; border-radius: .6vw; background: rgba(255, 255, 255, .1) center / cover; }
  .tvq-pst.small { width: 2.8vw; height: 4.2vw; border-radius: .4vw; }
  b { display: block; font-size: 1.4vw; font-weight: 600; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  small { display: block; font-size: 1.1vw; color: rgba(255, 255, 255, .6); margin-top: .2vw; }
  .tvq-bar { display: block; height: .35vw; border-radius: .35vw; background: rgba(255, 255, 255, .14); margin: .8vw 0 .4vw; overflow: hidden; }
  .tvq-bar i { display: block; height: 100%; background: #fff; border-radius: .35vw; transition: width .6s; }
  .tvq-row { display: flex; align-items: center; gap: 1.2vw; padding: .7vw 1.2vw; border-radius: 1.2vw; border: .18vw solid transparent; transition: transform .15s, background .15s; }
  .tvq-row > div { min-width: 0; }
  .tvq-row.held b { color: rgba(255, 255, 255, .55); }
  .tvq-focus { border-color: #fff; background: rgba(255, 255, 255, .1); transform: scale(1.03); }
  .tvq-n { width: 1.4vw; text-align: center; font-size: 1.1vw; color: rgba(255, 255, 255, .5); }
  .tvq-acts { display: flex; gap: .8vw; margin: .6vw 0 .6vw 5.2vw; }
  .tvq-acts b { display: inline-block; font-size: 1.1vw; padding: .5vw 1.1vw; border-radius: 999px; background: rgba(255, 255, 255, .1); color: rgba(255, 255, 255, .85); }
  .tvq-acts b.on { background: #fff; color: #000; }
  .tvq-acts b.red { color: #ff8a8a; }
  .tvq-acts b.red.on { background: #ff6b6b; color: #000; }
  .tvq-none { font-size: 1.2vw; color: rgba(255, 255, 255, .5); padding: 1vw 1.2vw; }
</style>
