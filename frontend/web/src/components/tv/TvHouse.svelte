<script>
  // The house on a TV: every light and the AC a big tile, lit in its own colour when it's on; a first tile turns
  // all the lights off (or on). OK on a tile opens it large, as a TV's quick panel: left and right move between
  // power, brightness (or temperature) and colour (or mode); up and down change it; Back closes. The remotes' learned
  // buttons are rows below, each pressed with OK. Changes are sent as they happen, a few times a second at most.
  import { onMount, tick } from "svelte";
  import Icon from "../common/Icon.svelte";
  import { every, failed, get, post } from "../../helpers/state.svelte.js";
  import { PRESETS, WHITES, stripCSS } from "../../helpers/logic.js";
  import { movieMode, setMovieMode } from "../../helpers/media.svelte.js";

  let { active = true, onEdge = () => {} } = $props();

  let data = $state(null);
  let problem = $state("");
  let r = $state(0), c = $state(0); // where the remote is: a row (of tiles, then of buttons) and a place in it
  let panel = $state(null); // { kind: "light" | "ac", id, col, ci }
  let pressed = $state("");
  let movie = $state(movieMode()); // on this TV: films dim the lights
  const COLS = 4;

  async function refresh() {
    try { data = await get("api/home"); problem = ""; } catch (err) { problem = (!err.away && err.message) || "The house isn't answering."; }
  }

  const stateOf = (i) => data?.states?.[i] || {};
  const lit = $derived((data?.lights || []).filter((_, i) => stateOf(i).on).length);
  const acs = $derived((data?.acs || []).filter((a) => a.learned?.length));
  // The tiles: all off (or on), each light, each AC.
  const tiles = $derived(data ? [
    ...(data.lights.length ? [{ kind: "all" }, { kind: "movie" }] : []),
    ...data.lights.map((l, i) => ({ kind: "light", id: l.id, l, st: stateOf(i) })),
    ...acs.map((a) => ({ kind: "ac", id: a.id, a })),
  ] : []);
  const groups = $derived.by(() => {
    const out = new Map();
    for (const b of data?.buttons || []) {
      const g = b.group || "Remote";
      if (!out.has(g)) out.set(g, []);
      out.get(g).push(b);
    }
    return [...out];
  });
  // The rows the remote moves through: the tiles four to a row, then one row per remote.
  const rows = $derived([
    ...Array.from({ length: Math.ceil(tiles.length / COLS) }, (_, i) => ({ kind: "tiles", items: tiles.slice(i * COLS, i * COLS + COLS) })),
    ...groups.map(([name, buttons]) => ({ kind: "buttons", name, items: buttons })),
  ]);
  const tileRows = $derived(Math.ceil(tiles.length / COLS));
  const summary = $derived.by(() => {
    if (!data) return "";
    const parts = [];
    if (data.lights.length) parts.push(lit ? `${lit} ${lit === 1 ? "light" : "lights"} on` : "All lights off");
    for (const a of acs) parts.push(a.state.power ? `${a.name} ${a.state.mode === "fan" ? "on fan" : `at ${a.state.temp}°`}` : `${a.name} off`);
    return parts.join("  ·  ");
  });

  // ---- Sending ----
  const timers = {};
  function setLight(id, change, wait = 0) {
    const i = data.lights.findIndex((l) => l.id === id);
    if (i < 0) return;
    // Shown at once; sent after a moment while the remote is still pressing.
    data.states[i] = { ...data.states[i], ...(change.power != null ? { on: change.power } : {}), ...(change.brightness != null ? { brightness: change.brightness, on: true } : {}),
      ...(change.rgb ? { rgb: change.rgb, look: null, on: true } : {}) };
    clearTimeout(timers[id]);
    const send = async () => {
      try { data.states[i] = await post("api/home/light", { light: id, ...change }); } catch (err) { failed(err); }
    };
    if (wait) timers[id] = setTimeout(send, wait); else send();
  }
  function setAC(a, change, wait = 0) {
    const next = { ...a.state, ...change };
    data.acs = data.acs.map((x) => (x.id === a.id ? { ...x, state: next } : x));
    clearTimeout(timers[a.id]);
    const send = async () => {
      try {
        const got = await post("api/home/ac/set", { ac: a.id, ...next });
        data.acs = data.acs.map((x) => (x.id === a.id ? got : x));
      } catch (err) { failed(err); }
    };
    if (wait) timers[a.id] = setTimeout(send, wait); else send();
  }
  async function allLights() {
    const power = lit === 0;
    await Promise.all(data.lights.map((l) => setLight(l.id, { power })));
  }
  async function press(b) {
    pressed = b.id;
    try { await post("api/home/press", { button: b.id }); } catch (err) { failed(err); }
    setTimeout(() => { if (pressed === b.id) pressed = ""; }, 300);
  }

  // ---- The panel ----
  const COLOURS = [...WHITES.map(([hex, name]) => ({ hex, name })), ...PRESETS.slice(2).map((hex) => ({ hex, name: "" }))];
  const MODE_NAMES = { cool: "Cool", dry: "Dry", fan: "Fan", auto: "Auto", heat: "Heat", turbo: "Turbo" };
  const openLight = $derived(panel?.kind === "light" ? data?.lights.find((l) => l.id === panel.id) : null);
  const openSt = $derived(openLight ? stateOf(data.lights.indexOf(openLight)) : {});
  const openAC = $derived(panel?.kind === "ac" ? data?.acs.find((a) => a.id === panel.id) : null);
  const acModes = $derived(openAC ? (openAC.modes || ["cool"]).filter((m) => m !== "turbo") : []);

  function open(t) {
    if (t.kind === "all") { allLights(); return; }
    if (t.kind === "movie") { movie = !movie; setMovieMode(movie); return; }
    if (t.kind === "light") {
      const hex = (t.st.rgb || "").toLowerCase();
      panel = { kind: "light", id: t.id, col: 1, ci: Math.max(0, COLOURS.findIndex((x) => x.hex === hex)) };
    } else panel = { kind: "ac", id: t.id, col: 1 };
  }
  function panelKey(k) {
    if (k === "ArrowLeft") panel.col = Math.max(0, panel.col - 1);
    else if (k === "ArrowRight") panel.col = Math.min(2, panel.col + 1);
    else if (k === "Enter" || k === " ") {
      if (panel.col === 0) {
        if (openLight) setLight(openLight.id, { power: !openSt.on });
        else if (openAC) setAC(openAC, { power: !openAC.state.power });
      } else panel = null;
    } else {
      const d = k === "ArrowUp" ? 1 : -1;
      if (openLight) {
        if (panel.col === 0) setLight(openLight.id, { power: d > 0 });
        else if (panel.col === 1) setLight(openLight.id, { brightness: Math.max(1, Math.min(100, Math.round(((openSt.on ? openSt.brightness : 0) || 0) / 10) * 10 + d * 10)) }, 250);
        else {
          panel.ci = (panel.ci - d + COLOURS.length) % COLOURS.length;
          setLight(openLight.id, { rgb: COLOURS[panel.ci].hex, brightness: openSt.brightness || 100 }, 250);
        }
      } else if (openAC) {
        if (panel.col === 0) setAC(openAC, { power: d > 0 });
        else if (panel.col === 1) setAC(openAC, { power: true, temp: Math.max(openAC.min, Math.min(openAC.max, openAC.state.temp + d)) }, 600);
        else {
          const i = acModes.indexOf(openAC.state.mode);
          setAC(openAC, { power: true, mode: acModes[(i - d + acModes.length) % acModes.length] }, 600);
        }
      }
    }
  }

  // ---- The remote ----
  function onKey(ev) {
    const k = ev.key;
    if (!active || !["ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight", "Enter", " "].includes(k)) return;
    ev.preventDefault();
    ev.stopImmediatePropagation();
    if (panel) { panelKey(k); return; }
    const row = rows[r];
    if (!row) { if (k === "ArrowUp") onEdge(); return; }
    if (k === "ArrowLeft") c = Math.max(0, c - 1);
    else if (k === "ArrowRight") c = Math.min(row.items.length - 1, c + 1);
    else if (k === "ArrowUp") { if (r === 0) onEdge(); else { r--; c = Math.min(c, rows[r].items.length - 1); } }
    else if (k === "ArrowDown") { if (r < rows.length - 1) { r++; c = Math.min(c, rows[r].items.length - 1); } }
    else if (row.kind === "tiles") open(row.items[c]);
    else press(row.items[c]);
    reveal();
  }
  let el = $state();
  async function reveal() {
    await tick();
    el?.querySelector(".th-focus")?.scrollIntoView({ block: "center", behavior: "smooth" });
  }
  export function back() {
    if (panel) { panel = null; return true; }
    return false;
  }

  onMount(() => {
    refresh();
    window.addEventListener("keydown", onKey, true);
    const stop = every(15000, () => { if (!panel) refresh(); });
    return () => { stop(); window.removeEventListener("keydown", onKey, true); };
  });

  const glow = (t) => (t.kind === "light" && t.st.on ? (t.st.look ? stripCSS(t.st.look) : t.st.rgb || "#ffd9a0") : "");
</script>

<div class="th" class:active bind:this={el} style:--room={tiles.map(glow).find(Boolean) || "transparent"}>
  <div class="th-room"></div>
  <header class="th-head">
    <h1>House</h1>
    <p>{problem || summary || "Looking for devices…"}</p>
  </header>

  {#if data && !tiles.length && !groups.length}
    <p class="th-empty">No lights or remotes yet. Add them in V-alt on your phone.</p>
  {/if}

  <div class="th-grid">
    {#each tiles as t, i (t.kind + (t.id || ""))}
      {@const focus = active && !panel && r === Math.floor(i / COLS) && c === i % COLS}
      {#if t.kind === "all"}
        <div class="th-tile all" class:th-focus={focus}>
          <span class="th-icon"><Icon name="power" /></span>
          <span class="th-name">{lit ? "All off" : "All on"}</span>
          <span class="th-sub">{lit ? `${lit} on now` : "Every light"}</span>
        </div>
      {:else if t.kind === "movie"}
        <div class="th-tile movie" class:on={movie} class:th-focus={focus}>
          <span class="th-icon"><Icon name="video" /></span>
          <span class="th-name">Movie mode</span>
          <span class="th-sub">{movie ? "Lights dim for films" : "Off"}</span>
        </div>
      {:else if t.kind === "light"}
        <div class="th-tile" class:on={t.st.on} class:away={!t.st.reachable} class:th-focus={focus} style:--glow={glow(t)}>
          <span class="th-icon"><Icon name="bulb" /></span>
          {#if t.st.on}<span class="th-temp">{t.st.brightness}<small>%</small></span>{/if}
          <span class="th-name">{t.l.name}</span>
          <span class="th-sub">{!t.st.reachable ? "Not answering" : t.st.on ? "On" : "Off"}</span>
          {#if t.st.on}<span class="th-level"><i style:width="{t.st.brightness}%"></i></span>{/if}
        </div>
      {:else}
        <div class="th-tile th-ac" class:on={t.a.state.power} class:th-focus={focus}>
          <span class="th-icon"><Icon name="snow" /></span>
          {#if t.a.state.power && t.a.state.mode !== "fan"}<span class="th-temp">{t.a.state.temp}°</span>{/if}
          <span class="th-name">{t.a.name}</span>
          <span class="th-sub">{t.a.state.power ? `${MODE_NAMES[t.a.state.mode] || t.a.state.mode}` : "Off"}</span>
        </div>
      {/if}
    {/each}
  </div>

  {#each groups as [name, buttons], gi (name)}
    <section class="th-remote">
      <h2>{name}</h2>
      <div class="th-keys">
        {#each buttons as b, bi (b.id)}
          <span class="th-key" class:pressed={pressed === b.id} class:th-focus={active && !panel && r === tileRows + gi && c === bi}>{b.label}</span>
        {/each}
      </div>
    </section>
  {/each}
</div>

{#if panel && (openLight || openAC)}
  <div class="th-scrim">
    <div class="th-panel" class:on={openLight ? openSt.on : openAC.state.power} style:--glow={openLight && openSt.on ? (openSt.look ? stripCSS(openSt.look) : openSt.rgb) : ""}>
      <div class="th-panel-head">
        <h2>{openLight?.name || openAC.name}</h2>
        <p>{openLight ? (openSt.on ? `On · ${openSt.brightness}%` : "Off") : openAC.state.power ? `${MODE_NAMES[openAC.state.mode] || ""} · ${openAC.state.temp}°` : "Off"}</p>
      </div>
      <div class="th-controls">
        <div class="th-ctl" class:th-focus={panel.col === 0}>
          <span class="th-power" class:lit={openLight ? openSt.on : openAC.state.power}><Icon name="power" /></span>
          <span class="th-ctl-name">{(openLight ? openSt.on : openAC.state.power) ? "On" : "Off"}</span>
        </div>
        {#if openLight}
          <div class="th-ctl" class:th-focus={panel.col === 1}>
            <span class="th-slider"><i style:height="{openSt.on ? openSt.brightness : 0}%"></i></span>
            <span class="th-ctl-name">Brightness</span>
          </div>
          <div class="th-ctl" class:th-focus={panel.col === 2}>
            <span class="th-wheel">
              {#each [-2, -1, 0, 1, 2] as off (off)}
                {@const x = COLOURS[(panel.ci + off + COLOURS.length) % COLOURS.length]}
                <i class:mid={off === 0} style:background={x.hex} style:--o={off}></i>
              {/each}
            </span>
            <span class="th-ctl-name">{COLOURS[panel.ci].name || "Colour"}</span>
          </div>
        {:else}
          <div class="th-ctl" class:th-focus={panel.col === 1}>
            <span class="th-slider temp"><b>{openAC.state.temp}°</b><small>▲<br />▼</small></span>
            <span class="th-ctl-name">Temperature</span>
          </div>
          <div class="th-ctl" class:th-focus={panel.col === 2}>
            <span class="th-modes">{#each acModes as m (m)}<i class:on={m === openAC.state.mode}>{MODE_NAMES[m] || m}</i>{/each}</span>
            <span class="th-ctl-name">Mode</span>
          </div>
        {/if}
      </div>
      <p class="th-hint">◀ ▶ choose · ▲ ▼ change · Back to close</p>
    </div>
  </div>
{/if}

<style>
  /* The room: dark, washed from above by the colour of a light that's on. */
  .th { position: fixed; inset: 0; padding: calc(var(--bar) + 4vh) var(--tv-x) 8vh; overflow: hidden; color: #fff; font-family: var(--sans); background: #000; }
  .th-room { position: absolute; left: 20%; right: 20%; top: -45%; height: 70%; border-radius: 50%; background: var(--room); opacity: .26; filter: blur(7vw); pointer-events: none; }
  .th > *:not(.th-room) { position: relative; }
  .th-head h1 { margin: 0; font-size: 2.9vw; font-weight: 800; letter-spacing: -.035em; }
  .th-head p { margin: 1vh 0 0; font-size: var(--tv-body); color: rgba(255, 255, 255, .65); }
  .th-empty { font-size: var(--tv-body); color: rgba(255, 255, 255, .6); }
  .th-grid { display: grid; grid-template-columns: repeat(4, 1fr); gap: 1.6vw; margin-top: 7vh; }
  /* A tile: frosted glass when off; when on, the light's own colour glows softly through it. */
  .th-tile { position: relative; display: flex; flex-direction: column; justify-content: flex-end; gap: .6vh; height: 42vh; padding: 3.4vh 1.8vw; border-radius: 1.6vw; overflow: hidden;
    background: rgba(255, 255, 255, .07); box-shadow: inset 0 0 0 1px rgba(255, 255, 255, .08), inset 0 1px 0 rgba(255, 255, 255, .1);
    transition: transform var(--tv-quick) var(--tv-ease), box-shadow var(--tv-quick), background .3s; }
  .th-tile.on::before { content: ""; position: absolute; inset: -35%; background: var(--glow); opacity: .62; filter: blur(3vw); }
  .th-tile.on::after { content: ""; position: absolute; inset: 0; background: linear-gradient(0deg, rgba(0, 0, 0, .45), rgba(0, 0, 0, 0) 55%), radial-gradient(120% 80% at 15% 0%, rgba(255, 255, 255, .16), transparent 60%); }
  .th-tile.movie.on { background: linear-gradient(160deg, rgba(191, 90, 242, .4), rgba(94, 92, 230, .18)); }
  .th-tile.th-ac.on { background: linear-gradient(160deg, rgba(90, 200, 250, .36), rgba(10, 132, 255, .16)); }
  .th-tile.away { opacity: .45; }
  .th-tile > * { position: relative; z-index: 1; }
  .th-icon { position: absolute; top: 3vh; left: 1.8vw; display: grid; place-items: center; width: 4vw; height: 4vw; border-radius: 50%; background: rgba(255, 255, 255, .12); transition: background .2s, color .2s; }
  .th-tile.on .th-icon { background: #fff; color: #000; }
  .th-tile.all .th-icon { background: rgba(255, 255, 255, .9); color: #000; }
  .th-icon :global(svg) { width: 2vw; height: 2vw; stroke-width: 1.9; }
  .th-temp { position: absolute; top: 2.4vh; right: 1.8vw; font-size: 3.4vw; font-weight: 250; letter-spacing: -.04em; line-height: 1; font-variant-numeric: tabular-nums; }
  .th-temp small { font-size: .45em; font-weight: 400; margin-left: .1em; opacity: .8; }
  .th-name { font-size: 1.55vw; font-weight: 700; letter-spacing: -.015em; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .th-sub { font-size: var(--tv-small); color: rgba(255, 255, 255, .72); }
  .th-level { height: .6vh; margin-top: 1vh; border-radius: 1vh; background: rgba(255, 255, 255, .22); overflow: hidden; }
  .th-level i { display: block; height: 100%; background: #fff; }
  .active .th-tile.th-focus { transform: scale(1.06); box-shadow: var(--tv-ring), var(--tv-lift); z-index: 2; }
  .th-remote { margin-top: 4vh; }
  .th-remote h2 { margin: 0 0 1.6vh; font-size: var(--tv-h2); font-weight: 700; }
  .th-keys { display: flex; flex-wrap: wrap; gap: 1vw; }
  .th-key { display: inline-flex; align-items: center; height: 6.4vh; padding: 0 1.8vw; border-radius: 99vw; font-size: var(--tv-body); font-weight: 650;
    background: rgba(255, 255, 255, .1); transition: transform var(--tv-quick) var(--tv-ease), background .15s, color .15s, box-shadow var(--tv-quick); }
  .active .th-key.th-focus { background: #fff; color: #000; transform: scale(var(--tv-grow)); box-shadow: var(--tv-lift); }
  .th-key.pressed { transform: scale(.94) !important; }
  /* The panel: one device large, its controls side by side. */
  .th-scrim { position: fixed; inset: 0; z-index: 95; display: grid; place-items: center; background: rgba(0, 0, 0, .72); backdrop-filter: blur(24px); animation: th-in .25s var(--tv-ease); }
  @keyframes th-in { from { opacity: 0; } }
  .th-panel { position: relative; width: 62vw; padding: 5vh 3vw 4vh; border-radius: 2vw; background: rgba(30, 30, 32, .92); box-shadow: 0 4vh 10vh rgba(0, 0, 0, .6); overflow: hidden;
    animation: th-up .32s var(--tv-ease); color: #fff; font-family: var(--sans); }
  @keyframes th-up { from { transform: translateY(4vh) scale(.97); opacity: 0; } }
  .th-panel.on::before { content: ""; position: absolute; inset: -30%; background: var(--glow, transparent); opacity: .3; filter: blur(5vw); pointer-events: none; }
  .th-panel > * { position: relative; }
  .th-panel-head h2 { margin: 0; font-size: var(--tv-h1); font-weight: 800; letter-spacing: -.02em; }
  .th-panel-head p { margin: .6vh 0 0; font-size: var(--tv-body); color: rgba(255, 255, 255, .7); }
  .th-controls { display: grid; grid-template-columns: repeat(3, 1fr); gap: 2vw; margin-top: 4vh; }
  .th-ctl { display: grid; justify-items: center; gap: 2vh; padding: 3vh 1vw; border-radius: 1.4vw; transition: background .15s, box-shadow var(--tv-quick), transform var(--tv-quick) var(--tv-ease); }
  .th-ctl.th-focus { background: rgba(255, 255, 255, .1); box-shadow: var(--tv-ring); transform: scale(1.03); }
  .th-ctl-name { font-size: var(--tv-body); font-weight: 650; }
  .th-power { display: grid; place-items: center; width: 9vw; height: 9vw; margin: 5.5vh 0; border-radius: 50%; background: rgba(255, 255, 255, .12); transition: background .2s, color .2s; }
  .th-power.lit { background: #fff; color: #000; }
  .th-power :global(svg) { width: 3.6vw; height: 3.6vw; stroke-width: 2.2; }
  .th-slider { position: relative; display: grid; place-items: center; width: 8.6vw; height: 30vh; border-radius: 2vw; overflow: hidden; background: rgba(255, 255, 255, .12); }
  .th-slider i { position: absolute; left: 0; right: 0; bottom: 0; background: rgba(255, 255, 255, .92); transition: height .2s var(--tv-ease); }
  .th-slider b { position: relative; font-size: 1.9vw; font-weight: 750; mix-blend-mode: difference; }
  .th-slider.temp { background: linear-gradient(180deg, rgba(255, 159, 69, .35), rgba(90, 200, 250, .35)); }
  .th-slider.temp b { font-size: 3.6vw; font-weight: 300; mix-blend-mode: normal; }
  .th-slider.temp small { position: absolute; right: 1vw; font-size: var(--tv-label); line-height: 2.4; color: rgba(255, 255, 255, .6); }
  .th-wheel { position: relative; width: 8.6vw; height: 30vh; }
  .th-wheel i { position: absolute; left: 50%; top: 50%; width: 3.4vw; height: 3.4vw; margin: -1.7vw 0 0 -1.7vw; border-radius: 50%; opacity: .55;
    transform: translateY(calc(var(--o) * 7.4vh)) scale(.8); transition: transform .25s var(--tv-ease); box-shadow: inset 0 0 0 1px rgba(255, 255, 255, .2); }
  .th-wheel i.mid { opacity: 1; transform: scale(1.35); box-shadow: 0 0 0 .25vw #fff, 0 0 4vh var(--c, rgba(255, 255, 255, .3)); }
  .th-modes { display: grid; align-content: center; gap: 1vh; height: 30vh; }
  .th-modes i { padding: 1vh 2vw; border-radius: 99vw; font-style: normal; font-size: var(--tv-body); font-weight: 600; text-align: center; color: rgba(255, 255, 255, .55); }
  .th-modes i.on { background: #fff; color: #000; }
  .th-hint { margin: 3vh 0 0; text-align: center; font-size: var(--tv-label); color: rgba(255, 255, 255, .5); }
</style>
