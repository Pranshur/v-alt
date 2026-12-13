<script>
  // When the TV is left on V-alt: your photos, one after another, drifting slowly and fading into the next, with the
  // time and a quiet line about the house (and the NAS, only when it needs a look). Any button brings V-alt back
  // (the shell's). Without photos, the time on black.
  import { onMount } from "svelte";
  import { fade } from "svelte/transition";
  import { every, get, thumbURL, ui } from "../../helpers/data.svelte.js";

  let photos = $state([]);
  let at = $state(0);
  let now = $state(new Date());
  let house = $state("");

  const time = $derived(now.toLocaleTimeString(undefined, { hour: "numeric", minute: "2-digit" }));
  const date = $derived(now.toLocaleDateString(undefined, { weekday: "long", day: "numeric", month: "long" }));
  const shown = $derived(photos[at % Math.max(photos.length, 1)]);

  async function load() {
    try {
      const d = await get("api/photos");
      photos = (d.entries || []).filter((e) => e.kind === "image").sort(() => Math.random() - 0.5).slice(0, 200);
    } catch { /* the time on black */ }
  }
  async function readHouse() {
    try {
      const d = await get("api/home");
      const parts = [];
      d.lights.forEach((l, i) => { const st = d.states?.[i]; if (st?.on) parts.push(`${l.name} ${st.brightness}%`); });
      for (const a of d.acs || []) if (a.state?.power && a.learned?.length) parts.push(`${a.name} ${a.state.temp}°`);
      house = parts.slice(0, 3).join("  ·  ");
    } catch { house = ""; }
  }

  onMount(() => {
    load();
    readHouse();
    const tick = setInterval(() => (now = new Date()), 10000);
    const next = setInterval(() => (at += 1), 12000);
    const stop = every(60000, readHouse);
    return () => { clearInterval(tick); clearInterval(next); stop(); };
  });
</script>

<div class="ta" transition:fade={{ duration: 900 }}>
  {#key shown?.path}
    {#if shown}<img class="d{at % 4}" src={thumbURL(shown.path, shown.mtime, "l")} alt="" transition:fade={{ duration: 2000 }} />{/if}
  {/key}
  <div class="ta-shade"></div>
  <div class="ta-text">
    <b>{time}</b>
    <span>{date}</span>
    {#if house}<small>{house}</small>{/if}
    {#if ui.alertLevel === "critical" || ui.alertLevel === "warning"}<small class="ta-nas">NAS needs a look</small>{/if}
  </div>
</div>

<style>
  .ta { position: fixed; inset: 0; z-index: 200; overflow: hidden; background: #000; cursor: none; font-family: var(--sans); color: #fff; }
  .ta img { position: absolute; inset: 0; width: 100%; height: 100%; object-fit: cover; animation: drift 14s linear forwards; }
  .ta img.d1 { animation-name: drift1; }
  .ta img.d2 { animation-name: drift2; }
  .ta img.d3 { animation-name: drift3; }
  @keyframes drift { from { transform: scale(1.02); } to { transform: scale(1.14) translate(-2%, -1%); } }
  @keyframes drift1 { from { transform: scale(1.14) translate(2%, 1%); } to { transform: scale(1.03); } }
  @keyframes drift2 { from { transform: scale(1.04) translate(2%, -1%); } to { transform: scale(1.14) translate(-1%, 1%); } }
  @keyframes drift3 { from { transform: scale(1.12) translate(-2%, 0); } to { transform: scale(1.03) translate(1%, -1%); } }
  .ta-shade { position: absolute; inset: 0; background: linear-gradient(20deg, rgba(0, 0, 0, .6), rgba(0, 0, 0, 0) 45%); }
  .ta-text { position: absolute; left: var(--tv-x); bottom: 7vh; display: grid; gap: .6vh; text-shadow: 0 .3vh 2vh rgba(0, 0, 0, .6); }
  .ta-text b { font-size: 6.4vw; font-weight: 250; letter-spacing: -.04em; line-height: 1; font-variant-numeric: tabular-nums; }
  .ta-text span { font-size: var(--tv-h2); font-weight: 600; }
  .ta-text small { margin-top: .8vh; font-size: var(--tv-small); color: rgba(255, 255, 255, .8); }
  .ta-nas { justify-self: start; padding: .5vh .9vw; border-radius: 99vw; background: rgba(255, 179, 64, .9); color: #000 !important; font-weight: 700; text-shadow: none; }
</style>
