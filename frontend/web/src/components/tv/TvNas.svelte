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

  // The day's temperatures as one line with the area under it, scaled to the board. A gap of more than three
  // readings' time (the drive asleep, the Pi off) breaks the line.
  const W = 1000, H = 200;
  const pts = $derived((h?.history || []).filter((s) => s.temp != null));
  const chart = $derived.by(() => {
    if (pts.length < 2) return null;
    const temps = pts.map((p) => p.temp);
    const lo = Math.min(...temps, 30) - 2, hi = Math.max(...temps, TEMP_LIMIT) + 2;
    const t0 = pts[0].t, t1 = pts[pts.length - 1].t;
    const steps = pts.slice(1).map((p, i) => p.t - pts[i].t).sort((a, b) => a - b);
    const gap = Math.max(1800, (steps[steps.length >> 1] || 0) * 3);
    const x = (t) => ((t - t0) / Math.max(t1 - t0, 1)) * W, y = (v) => (1 - (v - lo) / Math.max(hi - lo, 1)) * H;
    const runs = [];
    let run = [];
    for (const p of pts) { if (run.length && p.t - run[run.length - 1].t > gap) { runs.push(run); run = []; } run.push(p); }
    runs.push(run);
    const line = runs.map((r) => r.map((p, k) => `${k ? "L" : "M"}${x(p.t).toFixed(1)} ${y(p.temp).toFixed(1)}`).join("")).join("");
    const area = runs.filter((r) => r.length > 1).map((r) => `M${x(r[0].t).toFixed(1)} ${H}` + r.map((p) => `L${x(p.t).toFixed(1)} ${y(p.temp).toFixed(1)}`).join("") + `L${x(r[r.length - 1].t).toFixed(1)} ${H}Z`).join("");
    // Where the drive slept: a faint dotted line between the runs.
    const sleep = runs.slice(1).map((r, k) => { const a = runs[k][runs[k].length - 1], b = r[0]; return `M${x(a.t).toFixed(1)} ${y(a.temp).toFixed(1)}L${x(b.t).toFixed(1)} ${y(b.temp).toFixed(1)}`; }).join("");
    const last = pts[pts.length - 1];
    return { line, area, sleep, limit: y(TEMP_LIMIT), lastX: x(last.t) / W * 100, lastY: y(last.temp) / H * 100, last: last.temp, lo: Math.min(...temps), hi: Math.max(...temps), hours: Math.round((t1 - t0) / 3600) };
  });
  // The storage ring: how much of the drive is used, round.
  const R = 44, C = 2 * Math.PI * R;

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

<div class="tn tn-{level}">
  <div class="tn-glow"></div>
  {#if !h}
    <div class="tn-head solo"><h1>{nasCare.error ? "Can't reach the NAS" : "Checking the NAS…"}</h1></div>
  {:else}
    <div class="tn-top">
      <!-- Storage, as a ring: what's free in the middle. -->
      <section class="tn-ring">
        <svg viewBox="0 0 100 100" aria-hidden="true">
          <defs><linearGradient id="tn-ring-g" x1="0" y1="0" x2="1" y2="1"><stop offset="0" stop-color="#5ac8fa" /><stop offset="1" stop-color="#0a84ff" /></linearGradient></defs>
          <circle cx="50" cy="50" r={R} class="tn-track" />
          {#if h.drive.total}<circle cx="50" cy="50" r={R} class="used" stroke-dasharray="{(C * Math.max(usedPct, 1)) / 100} {C}" />{/if}
        </svg>
        <div class="tn-ring-text">
          {#if h.drive.total}
            <b>{bytes(h.drive.free)}</b><span>free</span>
          {:else}<b class="bad">No drive</b>{/if}
        </div>
        <p class="tn-ring-sub">{h.drive.total ? `${bytes(used)} used of ${bytes(h.drive.total)}` : "The drive isn't connected"}</p>
      </section>

      <div class="tn-side">
        <header class="tn-head">
          <span class="tn-sign"><Icon name={level === "good" ? "check" : "warning"} /></span>
          <div>
            <h1>{level === "good" ? "All good" : level === "critical" ? "Needs attention now" : "Worth a look"}</h1>
            <p>{stale ? `Health checks stopped ${ago(age)}` : `Checked ${ago(age)}`}  ·  {running} of {h.services.length} services running</p>
          </div>
        </header>
        {#if alerts.length}
          <div class="tn-alerts">
            {#each alerts.slice(0, 2) as a (a.key)}
              <div class="tn-alert {a.level}"><b>{a.title}</b><span>{a.detail}</span></div>
            {/each}
          </div>
        {/if}
        <div class="tn-stats">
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
            <span class="tn-sub">{bk.state === "not-set-up" ? "Not set up" : bk.last ? `${ago(Math.max(0, Date.now() / 1000 - bk.last))}` : ""}</span>
          </section>
          <section class="tn-card">
            <span class="tn-label">Updates</span>
            <span class="tn-big mid">{upd.state === "running" ? "Installing" : upd.reboot ? "Restart" : waiting ? `${waiting} waiting` : "Up to date"}</span>
            <span class="tn-sub">{upd.reboot ? "To finish updates" : upd.checked ? `Checked ${ago(Math.max(0, Date.now() / 1000 - upd.checked))}` : ""}</span>
          </section>
        </div>
      </div>
    </div>

    <section class="tn-chart">
      <div class="tn-chart-head">
        <span class="tn-label">Drive temperature</span>
        {#if chart}<span class="tn-range">{chart.lo}° – {chart.hi}° today  ·  dotted while asleep  ·  limit {TEMP_LIMIT}°</span>{/if}
      </div>
      {#if chart}
        <div class="tn-plot">
          <svg viewBox="0 0 {W} {H}" preserveAspectRatio="none" aria-hidden="true">
            <defs><linearGradient id="tn-area" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#5ac8fa" stop-opacity=".35" /><stop offset="1" stop-color="#5ac8fa" stop-opacity="0" /></linearGradient></defs>
            <line x1="0" x2={W} y1={chart.limit} y2={chart.limit} class="lim" />
            <path d={chart.area} class="area" />
            <path d={chart.sleep} class="sleep" />
            <path d={chart.line} class="line" />
          </svg>
          <span class="tn-now" style:left="{chart.lastX}%" style:top="{chart.lastY}%"><b>{chart.last}°</b></span>
        </div>
        <div class="tn-axis"><span>{chart.hours} h ago</span><span>Now</span></div>
      {:else}
        <p class="tn-sub">Not enough readings yet.</p>
      {/if}
    </section>
  {/if}
</div>

<style>
  .tn { position: fixed; inset: 0; padding: calc(var(--bar) + 4vh) var(--tv-x) 0; overflow: hidden; color: #fff; font-family: var(--sans); background: #000; --tint: #30d158; }
  .tn.tn-warning { --tint: #ffb340; }
  .tn.tn-critical { --tint: #ff453a; }
  .tn > *:not(.tn-glow) { position: relative; }
  .tn-glow { position: absolute; left: -15%; top: -40%; width: 70%; height: 80%; border-radius: 50%; background: var(--tint); opacity: .16; filter: blur(8vw); pointer-events: none; }
  .tn-top { display: grid; grid-template-columns: 30vw 1fr; gap: 4vw; align-items: center; }
  /* The ring */
  .tn-ring { position: relative; display: grid; justify-items: center; }
  .tn-ring svg { width: 24vw; height: 24vw; transform: rotate(-90deg); }
  .tn-ring circle { fill: none; stroke-width: 7; }
  .tn-ring .tn-track { stroke: rgba(255, 255, 255, .08); }
  .tn-ring .used { stroke: url(#tn-ring-g); stroke-linecap: round; filter: drop-shadow(0 0 .8vw rgba(90, 200, 250, .45)); }
  .tn-ring-text { position: absolute; top: 0; left: 0; right: 0; height: 24vw; display: grid; place-content: center; text-align: center; }
  .tn-ring-text b { font-size: 3.6vw; font-weight: 750; letter-spacing: -.04em; line-height: 1; }
  .tn-ring-text b.bad { color: #ff6961; font-size: 2.4vw; }
  .tn-ring-text span { margin-top: .8vh; font-size: var(--tv-body); color: rgba(255, 255, 255, .6); }
  .tn-ring-sub { margin: 2.4vh 0 0; font-size: var(--tv-small); color: rgba(255, 255, 255, .6); }
  /* Status and the four numbers */
  .tn-head { display: flex; align-items: center; gap: 1.4vw; }
  .tn-head.solo { margin-top: 10vh; }
  .tn-sign { display: grid; place-items: center; width: 4.4vw; height: 4.4vw; border-radius: 50%; background: var(--tint); color: #000; flex: none; box-shadow: 0 0 3vw color-mix(in srgb, var(--tint) 45%, transparent); }
  .tn-critical .tn-sign { color: #fff; }
  .tn-sign :global(svg) { width: 2.3vw; height: 2.3vw; stroke-width: 2.8; }
  h1 { margin: 0; font-size: 3vw; font-weight: 800; letter-spacing: -.035em; line-height: 1.05; }
  .tn-head p { margin: .8vh 0 0; font-size: var(--tv-small); color: rgba(255, 255, 255, .6); }
  .tn-alerts { display: grid; gap: 1vh; margin-top: 2.4vh; }
  .tn-alert { display: grid; gap: .4vh; padding: 1.6vh 1.3vw; border-radius: 1vw; background: rgba(255, 179, 64, .12); box-shadow: inset 0 0 0 1px rgba(255, 179, 64, .3); }
  .tn-alert.critical { background: rgba(255, 69, 58, .14); box-shadow: inset 0 0 0 1px rgba(255, 69, 58, .4); }
  .tn-alert b { font-size: var(--tv-body); }
  .tn-alert span { font-size: var(--tv-small); color: rgba(255, 255, 255, .72); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .tn-stats { display: grid; grid-template-columns: repeat(4, 1fr); gap: 1vw; margin-top: 3.4vh; }
  .tn-card { display: flex; flex-direction: column; gap: .9vh; min-width: 0; padding: 2.6vh 1.4vw; border-radius: 1.2vw; background: rgba(255, 255, 255, .06);
    box-shadow: inset 0 0 0 1px rgba(255, 255, 255, .07), inset 0 1px 0 rgba(255, 255, 255, .08); }
  .tn-label { font-size: var(--tv-label); font-weight: 700; letter-spacing: .14em; text-transform: uppercase; color: rgba(255, 255, 255, .55); }
  .tn-big { font-size: 2.8vw; font-weight: 700; letter-spacing: -.035em; line-height: 1.05; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; font-variant-numeric: tabular-nums; }
  .tn-big.mid { font-size: 1.75vw; line-height: 1.6; }
  .tn-sub { font-size: var(--tv-small); color: rgba(255, 255, 255, .6); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  /* The chart */
  .tn-chart { margin-top: 5vh; padding: 2.8vh 1.8vw 2.2vh; border-radius: 1.4vw; background: rgba(255, 255, 255, .05); box-shadow: inset 0 0 0 1px rgba(255, 255, 255, .06); }
  .tn-chart-head { display: flex; justify-content: space-between; align-items: baseline; }
  .tn-range { font-size: var(--tv-small); color: rgba(255, 255, 255, .55); }
  .tn-plot { position: relative; height: 15vh; margin-top: 2.4vh; }
  .tn-plot svg { position: absolute; inset: 0; width: 100%; height: 100%; overflow: visible; }
  .tn-plot .line { fill: none; stroke: #5ac8fa; stroke-width: 2.6; vector-effect: non-scaling-stroke; stroke-linejoin: round; stroke-linecap: round; }
  .tn-plot .sleep { fill: none; stroke: rgba(90, 200, 250, .4); stroke-width: 1.6; stroke-dasharray: 2 6; stroke-linecap: round; vector-effect: non-scaling-stroke; }
  .tn-plot .area { fill: url(#tn-area); }
  .tn-plot .lim { stroke: rgba(255, 105, 97, .55); stroke-width: 1.4; stroke-dasharray: 6 7; vector-effect: non-scaling-stroke; }
  .tn-now { position: absolute; width: 0; height: 0; }
  .tn-now::before { content: ""; position: absolute; left: -.45vw; top: -.45vw; width: .9vw; height: .9vw; border-radius: 50%; background: #5ac8fa; box-shadow: 0 0 0 .3vw rgba(90, 200, 250, .25); }
  .tn-now b { position: absolute; right: 1vw; bottom: .6vw; font-size: var(--tv-small); font-weight: 700; white-space: nowrap; }
  .tn-axis { display: flex; justify-content: space-between; margin-top: 1.2vh; font-size: var(--tv-label); color: rgba(255, 255, 255, .45); }
</style>
