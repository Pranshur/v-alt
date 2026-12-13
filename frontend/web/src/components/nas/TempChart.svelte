<script>
  // One series, one axis: the drive's temperature over the last day. Touch or hover to read a value.
  let { samples, limit } = $props();
  let width = $state(320);
  let hover = $state(null);
  const H = 72, TOP = 8, BOTTOM = 4;

  const pts = $derived(samples.filter((s) => s.temp != null));
  const lo = $derived(Math.min(...pts.map((p) => p.temp), 30));
  const hi = $derived(Math.max(...pts.map((p) => p.temp), limit));
  const t0 = $derived(pts[0]?.t ?? 0);
  const t1 = $derived(pts[pts.length - 1]?.t ?? 1);
  const x = (t) => (t1 === t0 ? width : ((t - t0) / (t1 - t0)) * width);
  const y = (v) => TOP + (1 - (v - lo) / Math.max(hi - lo, 1)) * (H - TOP - BOTTOM);
  const line = $derived.by(() => {
    let d = "";
    let prev = null;
    for (const p of pts) {
      // A gap of over 15 minutes means the Pi or the drive was off, so the line breaks instead of inventing data.
      d += `${prev === null || p.t - prev > 900 ? "M" : "L"}${x(p.t).toFixed(1)} ${y(p.temp).toFixed(1)}`;
      prev = p.t;
    }
    return d;
  });

  function track(ev) {
    const r = ev.currentTarget.getBoundingClientRect();
    const px = Math.max(0, Math.min(width, ev.clientX - r.left));
    let best = pts[0], bd = Infinity;
    for (const p of pts) { const d = Math.abs(x(p.t) - px); if (d < bd) { bd = d; best = p; } }
    hover = best;
  }
  const clock = (t) => new Date(t * 1000).toLocaleTimeString(undefined, { hour: "numeric", minute: "2-digit" });
  const tipX = $derived(hover ? Math.max(48, Math.min(width - 48, x(hover.t))) : 0);
  const span = $derived(t1 - t0 > 3600 ? `${Math.round((t1 - t0) / 3600)} h ago` : `${Math.max(1, Math.round((t1 - t0) / 60))} min ago`);
</script>

{#if pts.length >= 2}
  <!-- svelte-ignore a11y_no_static_element_interactions -->
  <div class="chart" bind:clientWidth={width} onpointermove={track} onpointerdown={track} onpointerleave={() => (hover = null)} onpointerup={() => (hover = null)}>
    <svg viewBox="0 0 {width} {H}" preserveAspectRatio="none" role="img" aria-label="Drive temperature over time">
      <line x1="0" x2={width} y1={y(limit)} y2={y(limit)} stroke="rgba(255,255,255,.28)" stroke-width="1" stroke-dasharray="3 4" />
      <path d={line} fill="none" stroke="#0a84ff" stroke-width="2" stroke-linejoin="round" stroke-linecap="round" />
      {#if hover}
        <line x1={x(hover.t)} x2={x(hover.t)} y1="0" y2={H} stroke="rgba(255,255,255,.3)" stroke-width="1" />
        <circle cx={x(hover.t)} cy={y(hover.temp)} r="4.5" fill="#0a84ff" stroke="#1c1c1e" stroke-width="2" />
      {/if}
    </svg>
    {#if hover}<div class="chart-tip" style:left="{tipX}px">{hover.temp}°C · {clock(hover.t)}</div>{/if}
    <div class="chart-foot"><span>{span}</span><span>Dashed line: {limit}°C limit</span><span>Now</span></div>
  </div>
{:else}
  <div class="chart-foot">The temperature chart fills in over the next hour.</div>
{/if}
