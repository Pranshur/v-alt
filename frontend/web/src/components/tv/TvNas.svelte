<script>
  // The NAS on a TV: a board to read from the sofa, not a page to work in. How it is, in one big line; what needs a
  // look, if anything; then the few numbers that matter, large, and the drive's temperature over the day. Nothing
  // here is pressed: changing things is the phone's. Up reaches the menu.
  import { onMount } from "svelte";
  import Icon from "../common/Icon.svelte";
  import { bytes, every } from "../../helpers/data.svelte.js";
  import { loadCare, nasCare, refreshHealth } from "../../helpers/nascare.svelte.js";

  let { active = true, onEdge = () => {} } = $props();

  const STALE = 30 * 60, TEMP_LIMIT = 55;
  const data = $derived(nasCare.data);
  const h = $derived(data?.health);
  const age = $derived(h ? Math.max(0, data.now - h.collectedAt) : 0);
  const stale = $derived(!!h && age > STALE);
  // What the phone shows as warnings (dismissed ones stay dismissed here too).
  const alerts = $derived([
    ...(data?.downloads === "broken" ? [{ key: "downloads", level: "critical", title: "Downloads aren't working", detail: "Restarting the Pi brings them back." }] : []),
    ...(h?.alerts || []),
  ].filter((a) => a.level === "critical" || data?.seen?.[a.key] !== a.detail));
  const level = $derived(alerts.some((a) => a.level === "critical") ? "critical" : alerts.length || stale ? "warning" : "good");
  const used = $derived(h?.drive.total ? h.drive.total - h.drive.free : 0);
  const usedPct = $derived(h?.drive.total ? (used / h.drive.total) * 100 : 0);
  const bk = $derived(nasCare.net?.backup || h?.backup || { state: "not-set-up" });
  const upd = $derived(nasCare.care?.updates || {});
  const waiting = $derived(upd.available?.length || 0);
  const running = $derived(h ? h.services.filter((x) => x.state === "active").length : 0);

  function ago(sec) {
    if (sec < 90) return "just now";
    if (sec < 5400) return `${Math.round(sec / 60)} min ago`;
    if (sec < 2 * 86400) return `${Math.round(sec / 3600)} h ago`;
    return `${Math.round(sec / 86400)} days ago`;
  }

  // The day's temperatures as one line, scaled to the board.
  const W = 1000, H = 160;
  const pts = $derived((h?.history || []).filter((s) => s.temp != null));
  const line = $derived.by(() => {
    if (pts.length < 2) return "";
    const lo = Math.min(...pts.map((p) => p.temp), 30), hi = Math.max(...pts.map((p) => p.temp), TEMP_LIMIT);
    const t0 = pts[0].t, t1 = pts[pts.length - 1].t;
    const x = (t) => ((t - t0) / Math.max(t1 - t0, 1)) * W, y = (v) => 8 + (1 - (v - lo) / Math.max(hi - lo, 1)) * (H - 16);
    let d = "", prev = null;
    for (const p of pts) { d += `${prev === null || p.t - prev > 900 ? "M" : "L"}${x(p.t).toFixed(1)} ${y(p.temp).toFixed(1)}`; prev = p.t; }
    return { d, limit: y(TEMP_LIMIT) };
  });

  function onKey(ev) {
    if (!active || !["ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight", "Enter", " "].includes(ev.key)) return;
    ev.preventDefault();
    ev.stopImmediatePropagation();
    if (ev.key === "ArrowUp") onEdge();
  }
  export const back = () => false;

  onMount(() => {
    refreshHealth();
    loadCare();
    window.addEventListener("keydown", onKey, true);
    const stop = every(30000, () => { refreshHealth(); loadCare(); });
    return () => { stop(); window.removeEventListener("keydown", onKey, true); };
  });
</script>

<div class="tn lvl-{level}">
  {#if !h}
    <div class="tn-head"><h1>{nasCare.error ? "Can't reach the NAS" : "Checking the NAS…"}</h1></div>
  {:else}
    <header class="tn-head">
      <span class="tn-sign"><Icon name={level === "good" ? "check" : "warning"} /></span>
      <div>
        <h1>{level === "good" ? "All good" : level === "critical" ? "Needs attention now" : "Worth a look"}</h1>
        <p>{stale ? `Health checks stopped ${ago(age)}` : `Checked ${ago(age)}`} · {running} of {h.services.length} services running</p>
      </div>
    </header>

    {#if alerts.length}
      <div class="tn-alerts">
        {#each alerts.slice(0, 3) as a (a.key)}
          <div class="tn-alert {a.level}"><b>{a.title}</b><span>{a.detail}</span></div>
        {/each}
      </div>
    {/if}

    <div class="tn-board">
      <section class="tn-card wide">
        <span class="tn-label">Storage</span>
        {#if h.drive.total}
          <span class="tn-big">{bytes(h.drive.free)}<small>&nbsp;free</small></span>
          <span class="tn-bar"><i style:width="{Math.max(usedPct, 1)}%"></i></span>
          <span class="tn-sub">{bytes(used)} used of {bytes(h.drive.total)}</span>
        {:else}
          <span class="tn-big bad">Not connected</span>
        {/if}
      </section>
      <section class="tn-card">
        <span class="tn-label">Drive</span>
        <span class="tn-big">{h.drive.asleep ? "Asleep" : h.drive.tempC != null ? `${h.drive.tempC}°` : "—"}</span>
        <span class="tn-sub">{h.drive.state !== "ok" ? "Not connected" : alerts.some((a) => a.key.startsWith("drive-") && a.level === "critical") ? "Problem" : "Healthy"}</span>
      </section>
      <section class="tn-card">
        <span class="tn-label">Pi</span>
        <span class="tn-big">{h.cpuTempC != null ? `${Math.round(h.cpuTempC)}°` : "—"}</span>
        <span class="tn-sub">{h.cpuPct != null ? `${Math.round(h.cpuPct)}% busy` : ""}</span>
      </section>
      <section class="tn-card">
        <span class="tn-label">Backup</span>
        <span class="tn-big mid">{bk.state === "not-set-up" ? "Off" : bk.state === "running" || bk.state === "waiting" ? "Copying" : bk.state === "failed" ? "Failed" : "Up to date"}</span>
        <span class="tn-sub">{bk.state === "not-set-up" ? "Not set up" : bk.last ? `Last copy ${ago(Math.max(0, Date.now() / 1000 - bk.last))}` : ""}</span>
      </section>
      <section class="tn-card">
        <span class="tn-label">Updates</span>
        <span class="tn-big mid">{upd.state === "running" ? "Installing" : upd.reboot ? "Restart" : waiting ? `${waiting} waiting` : "Up to date"}</span>
        <span class="tn-sub">{upd.reboot ? "To finish updates" : upd.checked ? `Checked ${ago(Math.max(0, Date.now() / 1000 - upd.checked))}` : ""}</span>
      </section>
      <section class="tn-card wide chart">
        <span class="tn-label">Drive temperature · last 24 hours<span class="tn-end">{TEMP_LIMIT}° limit</span></span>
        {#if line}
          <svg viewBox="0 0 {W} {H}" preserveAspectRatio="none" aria-hidden="true">
            <line x1="0" x2={W} y1={line.limit} y2={line.limit} class="lim" />
            <path d={line.d} />
          </svg>
        {:else}
          <span class="tn-sub">Not enough readings yet.</span>
        {/if}
      </section>
    </div>
  {/if}
</div>

<style>
  .tn { position: fixed; inset: 0; padding: calc(var(--bar) + 3vh) var(--tv-x) 0; overflow: hidden; color: #fff; font-family: var(--sans);
    background: radial-gradient(90% 70% at 15% 10%, var(--tint), #000 65%); --tint: rgba(48, 209, 88, .16); }
  .tn.lvl-warning { --tint: rgba(255, 179, 64, .18); }
  .tn.lvl-critical { --tint: rgba(255, 69, 58, .24); }
  .tn-head { display: flex; align-items: center; gap: 1.6vw; }
  .tn-sign { display: grid; place-items: center; width: 6.2vw; height: 6.2vw; border-radius: 50%; background: #30d158; color: #000; flex: none; }
  .lvl-warning .tn-sign { background: #ffb340; }
  .lvl-critical .tn-sign { background: #ff453a; color: #fff; }
  .tn-sign :global(svg) { width: 3.2vw; height: 3.2vw; stroke-width: 2.6; }
  h1 { margin: 0; font-size: var(--tv-display); font-weight: 800; letter-spacing: -.03em; line-height: 1.05; }
  .tn-head p { margin: .8vh 0 0; font-size: var(--tv-body); color: rgba(255, 255, 255, .7); }
  .tn-alerts { display: flex; gap: 1.2vw; margin-top: 3vh; }
  .tn-alert { flex: 1; display: grid; gap: .6vh; padding: 2vh 1.4vw; border-radius: 1vw; background: rgba(255, 179, 64, .14); box-shadow: inset 0 0 0 1px rgba(255, 179, 64, .35); }
  .tn-alert.critical { background: rgba(255, 69, 58, .16); box-shadow: inset 0 0 0 1px rgba(255, 69, 58, .45); }
  .tn-alert b { font-size: var(--tv-body); }
  .tn-alert span { font-size: var(--tv-small); color: rgba(255, 255, 255, .75); display: -webkit-box; -webkit-line-clamp: 2; -webkit-box-orient: vertical; overflow: hidden; }
  .tn-board { display: grid; grid-template-columns: repeat(4, 1fr); gap: 1.2vw; margin-top: 4vh; }
  .tn-card { display: flex; flex-direction: column; gap: 1vh; min-width: 0; padding: 2.6vh 1.6vw; border-radius: 1.1vw; background: rgba(255, 255, 255, .07);
    box-shadow: inset 0 0 0 1px rgba(255, 255, 255, .06); }
  .tn-card.wide { grid-column: span 4; }
  .tn-label { display: flex; font-size: var(--tv-label); font-weight: 700; letter-spacing: .14em; text-transform: uppercase; color: rgba(255, 255, 255, .6); }
  .tn-end { margin-left: auto; letter-spacing: .06em; }
  .tn-big { font-size: 3.2vw; font-weight: 750; letter-spacing: -.03em; line-height: 1.05; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .tn-big.mid { font-size: 2.3vw; }
  .tn-big small { font-size: .5em; font-weight: 600; color: rgba(255, 255, 255, .65); letter-spacing: 0; }
  .tn-big.bad { color: #ff6961; }
  .tn-sub { font-size: var(--tv-small); color: rgba(255, 255, 255, .65); }
  .tn-bar { height: 1.1vh; border-radius: 1vh; background: rgba(255, 255, 255, .12); overflow: hidden; }
  .tn-bar i { display: block; height: 100%; border-radius: inherit; background: linear-gradient(90deg, #0a84ff, #5ac8fa); }
  .chart svg { width: 100%; height: 13vh; overflow: visible; }
  .chart path { fill: none; stroke: #5ac8fa; stroke-width: 3; vector-effect: non-scaling-stroke; stroke-linejoin: round; }
  .chart .lim { stroke: rgba(255, 255, 255, .35); stroke-width: 1.5; stroke-dasharray: 6 6; vector-effect: non-scaling-stroke; }
</style>
