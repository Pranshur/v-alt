<script>
  // An air conditioner: its temperature, mode and fan, and power, each change sent as the one code for that whole
  // setting; and its setup, which learns those codes a row at a time from the AC's own remote.
  import Icon from "../common/Icon.svelte";
  import { tick } from "../../helpers/state.svelte.js";
  import { failed, leaving, post, toast } from "../../helpers/state.svelte.js";
  import { hearPress } from "../../helpers/state.svelte.js";

  let { ac: initial, remotes, close, changed, startSetup = false, owner = true } = $props();
  // svelte-ignore state_referenced_locally
  let ac = $state(initial);
  // svelte-ignore state_referenced_locally
  let view = $state(startSetup ? "setup" : "control"); // control, setup, learn
  let problem = $state("");

  const NAMES = { cool: "Cool", dry: "Dry", fan: "Fan", auto: "Auto", heat: "Heat", turbo: "Turbo", low: "Low", medium: "Medium", high: "High" };
  const MODES = ["cool", "dry", "fan", "auto", "heat", "turbo"], FANS = ["auto", "low", "medium", "high"];
  // Fan only has speeds, no temperature; turbo is one press. The others have a temperature and a fan speed.
  const usesTemp = (m) => m !== "fan" && m !== "turbo";
  const SWINGS = ["vertical", "horizontal"], SWING_NAMES = { "": "Off", vertical: "Vertical", horizontal: "Horizontal" };
  const swingNote = (sw) => (sw ? ` · Swing ${sw}` : "");
  const learned = (k) => ac.learned?.includes(k);
  const key = (s) => `${s.mode}/${s.fan}/${s.temp}`;

  // Control: changes go out at once, a run of + or − taps as one.
  // svelte-ignore state_referenced_locally
  let st = $state({ ...initial.state });
  let timer = null;
  function change(next, wait = 0) {
    tick();
    st = { ...st, ...next };
    clearTimeout(timer);
    timer = setTimeout(send, wait);
  }
  async function send() {
    problem = "";
    try {
      ac = await post("api/home/ac/set", { ac: ac.id, ...st });
      changed(ac);
    } catch (err) { problem = err.message; }
  }
  const temp = (d) => change({ power: true, temp: Math.max(ac.min, Math.min(ac.max, st.temp + d)) }, 450);

  // The dial: a 270° arc from the lowest temperature to the highest, dragged round to set it.
  const R = 104, C = 130, START = 135, SWEEP = 270;
  const at = (deg, r = R) => { const a = (deg * Math.PI) / 180; return [C + r * Math.cos(a), C + r * Math.sin(a)]; };
  const arc = (from, to) => { const [x1, y1] = at(from), [x2, y2] = at(to); return `M${x1} ${y1} A${R} ${R} 0 ${to - from > 180 ? 1 : 0} 1 ${x2} ${y2}`; };
  const frac = $derived(ac.max > ac.min ? (st.temp - ac.min) / (ac.max - ac.min) : 0);
  // The knob sits at the start and turns round the middle; the fill is the whole arc, shown up to the knob. Both
  // move together, smoothly, and follow a finger straight away while it's on the dial.
  const knob0 = at(START);
  let dial = $state(), turning = $state(false);
  function dialAt(ev) {
    const r = dial.getBoundingClientRect();
    const x = ((ev.clientX - r.left) / r.width) * 260 - C, y = ((ev.clientY - r.top) / r.height) * 260 - C;
    let rel = ((Math.atan2(y, x) * 180) / Math.PI - START + 720) % 360;
    if (rel > SWEEP) rel = rel > SWEEP + (360 - SWEEP) / 2 ? 0 : SWEEP;
    const t = Math.round(ac.min + (rel / SWEEP) * (ac.max - ac.min));
    if (t !== st.temp || !st.power) change({ power: true, temp: t }, 600);
  }
  const hasTemp = $derived(usesTemp(st.mode));
  // One of the options below the dial open at a time.
  let pane = $state("");
  const modeBefore = { v: "cool" };
  function turbo() {
    if (st.mode === "turbo") change({ power: true, mode: modeBefore.v });
    else { modeBefore.v = st.mode; change({ power: true, mode: "turbo" }); }
  }
  const MODE_ICON = { cool: "snow", dry: "drop", fan: "fan", auto: "refresh", heat: "sun", turbo: "bolt" };

  // Setup: what this AC is used with.
  // svelte-ignore state_referenced_locally
  let form = $state({ name: initial.name || "AC", remote: initial.remote || remotes[0]?.id, modes: [...(initial.modes || ["cool"])], fans: [...(initial.fans || ["auto", "low", "medium", "high"])], swings: [...(initial.swings || [])], min: initial.min || 18, max: initial.max || 26 });
  // How many settings there are to learn: each one once, and again for each swing.
  const total = $derived((form.modes.filter(usesTemp).length * form.fans.length * (form.max - form.min + 1) + (form.modes.includes("fan") ? form.fans.length : 0)) * (1 + form.swings.length) + (form.modes.includes("turbo") ? 1 : 0) + 1);
  const toggle = (list, v) => (list.includes(v) ? list.filter((x) => x !== v) : [...list, v]);
  async function saveSetup() {
    problem = "";
    try {
      ac = await post("api/home/ac", { id: ac.id, ...form });
      changed(ac);
      view = "plan";
      if (!st.mode) st = { ...ac.state };
    } catch (err) { problem = err.message; }
  }
  const rows = $derived(ac.modes ? ["", ...(ac.swings || [])].flatMap((sw) => ac.modes.filter(usesTemp).flatMap((m) => ac.fans.map((f) => ({ mode: m, fan: f, swing: sw })))) : []);
  const sfx = (sw) => (sw ? `@${sw}` : "");
  // A row V-alt makes itself: its mode has learned codes, and for swing, a press with that swing was learned.
  const workedOut = (r) => !!ac.workedOut && ac.learned?.some((k) => k.startsWith(r.mode + "/") && !k.includes("@")) && (!r.swing || ac.learned?.some((k) => k.endsWith("@" + r.swing)));
  // Single presses: off, turbo, and each fan-only speed.
  const singles = $derived([
    { key: "off", name: "Off", how: "Press Power once" },
    ...(ac.modes?.includes("turbo") ? [{ key: "turbo", name: "Turbo", how: "Press Turbo once" }] : []),
    ...(ac.modes?.includes("fan") ? ["", ...(ac.swings || [])].flatMap((sw) => ac.fans.map((f) => ({ key: `fan/${f}${sfx(sw)}`, name: `Fan only · ${NAMES[f]}${swingNote(sw)}`, how: `Choose Fan mode${sw ? ` with ${sw} swing on` : ""}, then press Fan speed until it shows ${NAMES[f]}` }))) : []),
  ]);
  const countFor = (r) => { let n = 0; for (let t = ac.min; t <= ac.max; t++) if (learned(`${r.mode}/${r.fan}/${t}${sfx(r.swing)}`)) n++; return n; };
  const span = $derived(ac.max - ac.min + 1);

  // Learning a row: the first press, TEMP down from one above the lowest, is the lowest; then each TEMP up is the
  // next. Each press heard is kept, and the next asked for.
  let lr = $state(null); // { mode, fan, t, phase: "ready" | "listening" | "done" | "failed", error }
  const left = leaving();
  async function listenFor(k) {
    const s = await hearPress(ac.remote, () => !!lr, { signal: left });
    if (s.state === "left") return false;
    if (s.state !== "heard") throw new Error(s.error || "Nothing was heard. Point the remote at the Broadlink, from close by.");
    ac = await post("api/home/ac/keep", { ac: ac.id, key: k });
    changed(ac);
    return true;
  }
  async function runRow() {
    lr = { ...lr, phase: "listening", error: "" };
    try {
      while (lr && lr.t <= ac.max) {
        const ok = await listenFor(lr.mode === "off" ? "off" : `${lr.mode}/${lr.fan}/${lr.t}${sfx(lr.swing)}`);
        if (!ok) return;
        if (lr.mode === "off") { lr = { ...lr, phase: "done" }; return; }
        lr = { ...lr, t: lr.t + 1 };
      }
      if (lr) lr = { ...lr, phase: "done" };
    } catch (err) { if (lr) lr = { ...lr, phase: "failed", error: err.message }; }
  }
  const learnRow = (r) => { lr = { ...r, t: ac.min, phase: "ready" }; view = "learn"; };
  // A single press: every press heard is kept for now, so getting the remote to the right setting takes as many
  // presses as it needs; Keep stores the last one.
  let one = $state(null); // { key, name, how, presses, listening, error }
  async function learnSingle(item) {
    one = { ...item, presses: 0, listening: true, error: "" };
    view = "one";
    const me = one;
    try {
      while (one === me || one?.key === me.key) {
        const st = await hearPress(ac.remote, () => one?.key === me.key, { every: 600, signal: left });
        if (!one || one.key !== me.key) return;
        if (st.state === "heard") one = { ...one, presses: one.presses + 1 };
      }
    } catch (err) { if (one) one = { ...one, error: err.message, listening: false }; }
  }
  async function keepSingle() {
    try {
      ac = await post("api/home/ac/keep", { ac: ac.id, key: one.key, last: true });
      changed(ac);
      one = null;
      view = "plan";
    } catch (err) { one = { ...one, error: err.message }; }
  }
</script>

<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
<div class="scrim dash-scrim" onclick={(ev) => { if (ev.target === ev.currentTarget && lr?.phase !== "listening") close(); }}>
  <div class="dash-sheet ac" role="dialog" aria-modal="true" aria-label={ac.name || "AC"}>
    <div class="ls-head">
      {#if view === "plan" || view === "learn" || view === "one"}<button class="round" aria-label="Back" onclick={() => { lr = null; one = null; view = view === "plan" ? "control" : "plan"; }}><Icon name="back" /></button>{:else}<span class="ls-name">{view === "setup" ? (ac.id ? "AC settings" : "Add your AC") : ac.name}</span>{/if}
      {#if view === "control" && owner}<button class="round acx-gear" aria-label="Settings learned" onclick={() => (view = "plan")}><Icon name="gear" /></button>{/if}
      <button class="round" aria-label="Close" onclick={() => { lr = null; one = null; close(); }}><Icon name="close" /></button>
    </div>

    {#if view === "control"}
      <div class="acx" class:off={!st.power} class:warm={st.mode === "heat"}>
        <div class="acx-dial">
          <svg viewBox="0 0 260 260" bind:this={dial} class:turning role="slider" tabindex="0" aria-label="Temperature" aria-valuemin={ac.min} aria-valuemax={ac.max} aria-valuenow={st.temp} aria-disabled={!hasTemp}
            onpointerdown={(ev) => { if (!hasTemp) return; turning = true; dial.setPointerCapture(ev.pointerId); dialAt(ev); }}
            onpointermove={(ev) => { if (turning) dialAt(ev); }} onpointerup={() => (turning = false)} onpointercancel={() => (turning = false)}
            onkeydown={(ev) => { const d = { ArrowUp: 1, ArrowRight: 1, ArrowDown: -1, ArrowLeft: -1 }[ev.key]; if (d && hasTemp) { ev.preventDefault(); temp(d); } }}>
            <defs><linearGradient id="acx-g" x1="0" y1="1" x2="1" y2="0"><stop offset="0" stop-color="var(--acx-a)" /><stop offset="1" stop-color="var(--acx-b)" /></linearGradient></defs>
            {#each Array(ac.max - ac.min + 1) as _, i (i)}
              {@const d = START + (SWEEP * i) / Math.max(ac.max - ac.min, 1)}
              {@const [x1, y1] = at(d, R + 16)}{@const [x2, y2] = at(d, R + (i % 2 ? 19 : 23))}
              <line class="acx-tick" class:lit={hasTemp && st.power && ac.min + i <= st.temp} x1={x1} y1={y1} x2={x2} y2={y2} />
            {/each}
            <path class="acx-track" d={arc(START, START + SWEEP)} />
            <path class="acx-fill" class:gone={!hasTemp || !st.power || frac <= 0} d={arc(START, START + SWEEP)} pathLength="100" stroke-dasharray="100 100" stroke-dashoffset={100 - 100 * frac} />
            {#if hasTemp}<g class="acx-turn" style:transform="rotate({SWEEP * frac}deg)"><circle class="acx-knob" cx={knob0[0]} cy={knob0[1]} r="12" /></g>{/if}
          </svg>
          <div class="acx-mid">
            <span class="acx-mode"><Icon name={MODE_ICON[st.mode] || "snow"} />{!st.power ? "Off" : st.mode === "fan" ? "Fan only" : NAMES[st.mode]}</span>
            {#if hasTemp}<b class="acx-temp">{st.temp}<small>°</small></b>{:else}<b class="acx-temp acx-word">{st.mode === "turbo" ? "Max" : NAMES[st.fan]}</b>{/if}
            <span class="acx-sub">{st.mode === "turbo" ? "Cooling fast" : `Fan ${NAMES[st.fan]?.toLowerCase()}${st.swing ? ` · ${SWING_NAMES[st.swing]} swing` : ""}`}</span>
          </div>
          <button class="acx-power" class:on={st.power} aria-label={st.power ? "Turn off" : "Turn on"} onclick={() => change({ power: !st.power })}><Icon name="power" /></button>
        </div>
        {#if hasTemp}
          <div class="acx-steps">
            <button class="round" aria-label="Cooler" disabled={st.temp <= ac.min} onclick={() => temp(-1)}><Icon name="minus" /></button>
            <button class="round" aria-label="Warmer" disabled={st.temp >= ac.max} onclick={() => temp(1)}><Icon name="plus" /></button>
          </div>
        {/if}
      </div>
      {#if problem}<p class="nd-note ac-note">{problem}{#if owner} <button class="link-soft" onclick={() => (view = "plan")}>Set it up</button>{/if}</p>{/if}

      <div class="acx-tiles">
        {#each [["mode", "Mode", MODE_ICON[st.mode === "turbo" ? modeBefore.v : st.mode] || "snow", NAMES[st.mode === "turbo" ? modeBefore.v : st.mode]], ["fan", "Fan", "fan", NAMES[st.fan]], ...(ac.swings?.length ? [["swing", "Swing", "swing", SWING_NAMES[st.swing || ""]]] : [])] as [id, label, icon, value] (id)}
          <button class="acx-tile" class:open={pane === id} aria-expanded={pane === id} disabled={st.mode === "turbo" && id !== "mode"} onclick={() => (pane = pane === id ? "" : id)}>
            <Icon name={icon} /><span><small>{label}</small>{value}</span>
          </button>
        {/each}
        {#if ac.modes.includes("turbo")}
          <button class="acx-tile" class:lit={st.mode === "turbo" && st.power} aria-pressed={st.mode === "turbo"} onclick={turbo}><Icon name="bolt" /><span><small>Turbo</small>{st.mode === "turbo" ? "On" : "Off"}</span></button>
        {/if}
      </div>
      {#if pane}
        <div class="acx-opts" role="radiogroup" aria-label={pane}>
          {#if pane === "mode"}{#each ac.modes.filter((m) => m !== "turbo") as m (m)}<button class="lk-chip" role="radio" aria-checked={st.mode === m} onclick={() => { change({ power: true, mode: m }); pane = ""; }}>{NAMES[m]}</button>{/each}
          {:else if pane === "fan"}{#each ac.fans as x (x)}<button class="lk-chip" role="radio" aria-checked={st.fan === x} onclick={() => { change({ power: true, fan: x }); pane = ""; }}>{NAMES[x]}</button>{/each}
          {:else}{#each ["", ...ac.swings] as x (x)}<button class="lk-chip" role="radio" aria-checked={(st.swing || "") === x} onclick={() => { change({ power: true, swing: x }); pane = ""; }}>{SWING_NAMES[x]}</button>{/each}{/if}
        </div>
      {/if}

    {:else if view === "setup"}
      <div class="ac-setup ac-wide">
        <div class="nd-group nf-fields">
          <label class="nf-field"><span>Name</span><input bind:value={form.name} autocomplete="off" /></label>
          <div class="nf-field"><span>Temperature</span>
            <div class="ac-range">
              <button class="ac-mini" aria-label="Lower minimum" onclick={() => (form.min = Math.max(16, form.min - 1))}>−</button><b>{form.min}°</b><button class="ac-mini" aria-label="Raise minimum" onclick={() => (form.min = Math.min(form.max, form.min + 1))}>+</button>
              <i>to</i>
              <button class="ac-mini" aria-label="Lower maximum" onclick={() => (form.max = Math.max(form.min, form.max - 1))}>−</button><b>{form.max}°</b><button class="ac-mini" aria-label="Raise maximum" onclick={() => (form.max = Math.min(32, form.max + 1))}>+</button>
            </div>
          </div>
        </div>
        {#each [["Modes", MODES, "modes"], ["Fan", FANS, "fans"], ["Swing", SWINGS, "swings"]] as [label, opts, field] (field)}
          <div class="ac-line"><span>{label}</span>
            <div class="ac-chips">{#each opts as o (o)}<button class:on={form[field].includes(o)} aria-pressed={form[field].includes(o)} onclick={() => (form[field] = toggle(form[field], o))}>{field === "swings" ? SWING_NAMES[o] : NAMES[o]}</button>{/each}</div>
          </div>
        {/each}
        <p class="nf-hint ac-sum">{ac.workedOut ? "V-alt understands this AC's remote, so most settings are worked out for you." : `Learn one row and a few presses; V-alt works out the rest once it understands the remote.`}</p>
        {#if problem}<p class="nd-note">{problem}</p>{/if}
        <button class="nf-primary" disabled={!form.modes.length || !form.fans.length || !form.name.trim()} onclick={saveSetup}>{ac.id ? "Save" : "Next"}</button>
      </div>

    {:else if view === "plan"}
      <div class="nf-step ac-wide">
        <h3>Learn the settings</h3>
        {#if ac.workedOut}<p class="ac-worked"><Icon name="check" />V-alt understands this AC's remote: anything not learned below is worked out from what you have.</p>
        {:else}<p class="nf-lede">One row at a time: set the remote's mode and fan, then follow the presses.</p>{/if}
        <div class="nd-group">
          {#each singles as it (it.key)}
            <button class="sheet-btn" onclick={() => learnSingle(it)}><Icon name={it.key === "off" ? "power" : it.key === "turbo" ? "bolt" : "refresh"} /><span class="bp-name"><span>{it.name}</span><small>{learned(it.key) ? "Learned" : it.how}</small></span>{#if learned(it.key)}<span class="ac-ok"><Icon name="check" /></span>{:else}<span class="chev"><Icon name="next" /></span>{/if}</button>
          {/each}
          {#each rows as r (r.mode + r.fan + r.swing)}
            {@const n = countFor(r)}
            <button class="sheet-btn" onclick={() => learnRow(r)}><Icon name="snow" /><span class="bp-name"><span>{NAMES[r.mode]} · Fan {NAMES[r.fan].toLowerCase()}{swingNote(r.swing)}</span><small>{n === span ? `${ac.min}–${ac.max}° learned` : workedOut(r) ? `Worked out by V-alt${n ? ` · ${n} learned` : ""}` : n ? `${n} of ${span} learned` : `${ac.min}–${ac.max}°`}</small></span>{#if n === span || workedOut(r)}<span class="ac-ok"><Icon name="check" /></span>{:else}<span class="chev"><Icon name="next" /></span>{/if}</button>
          {/each}
        </div>
        <button class="pw-alt" onclick={() => (view = "setup")}>Edit AC setup</button>
        {#if (ac.learned?.length || 0) > 1}<button class="nf-primary" onclick={() => (view = "control")}>Done</button>{/if}
      </div>

    {:else if view === "one" && one}
      <div class="nf-step nf-center ac-wide" role="status">
        <span class="nd-icon nf-icon"><Icon name="remote" /></span>
        <h3>{one.name}</h3>
        <p class="nf-lede">{one.how}, pointing the AC remote at the Broadlink. Every press is heard; when the remote shows {one.key === "off" ? "it's off" : one.name.replace("Fan only · ", "")}, tap Keep.</p>
        <p class="ac-heard">{one.presses ? `${one.presses} ${one.presses === 1 ? "press" : "presses"} heard` : "Listening…"}</p>
        {#if one.error}<p class="nd-note">{one.error}</p>{/if}
        <button class="nf-primary" disabled={!one.presses} onclick={keepSingle}>Keep last press</button>
      </div>
    {:else if view === "learn" && lr}
      <div class="nf-step nf-center ac-wide" role="status">
        {#if lr.phase === "ready"}
          <span class="nd-icon nf-icon"><Icon name="remote" /></span>
          <h3>{lr.mode === "off" ? "Turning off" : `${NAMES[lr.mode]} · Fan ${NAMES[lr.fan].toLowerCase()}${swingNote(lr.swing)}`}</h3>
          <p class="nf-lede">{lr.mode === "off" ? "Point the AC remote at the Broadlink, from close by. When you're ready, you'll press Power once." : `On the AC remote, choose ${NAMES[lr.mode]} and fan ${NAMES[lr.fan].toLowerCase()}${lr.swing ? `, turn ${lr.swing} swing on` : ""}, and get it to ${lr.t + 1}°. Point it at the Broadlink, from close by.`}</p>
          <button class="nf-primary" onclick={runRow}>Ready</button>
        {:else if lr.phase === "listening"}
          <span class="ac-big">{lr.mode === "off" ? "" : `${lr.t}°`}</span>
          <h3>{lr.mode === "off" ? "Press Power" : lr.t === ac.min ? "Press TEMP ▼ once" : "Press TEMP ▲"}</h3>
          <p class="nf-lede">{lr.mode === "off" ? "Once, to switch the AC off." : `To ${lr.t}°. Each press is learned, then the next is asked for.`}</p>
          {#if lr.mode !== "off"}<div class="ac-progress">{#each Array(span) as _, i (i)}<i class:done={ac.min + i < lr.t}></i>{/each}</div>{/if}
          <span class="nf-ring ac-ring"></span>
        {:else if lr.phase === "done"}
          <span class="nf-done"><Icon name="check" /></span>
          <h3>{lr.mode === "off" ? "Off is learned" : "Row learned"}</h3>
          <p class="nf-lede">{lr.mode === "off" ? "V-alt can switch the AC off now." : `${NAMES[lr.mode]} · Fan ${NAMES[lr.fan].toLowerCase()}, ${ac.min}–${ac.max}°.`}</p>
          <button class="nf-primary" onclick={() => { lr = null; view = "plan"; }}>Next row</button>
        {:else}
          <span class="nf-done pw-fail"><Icon name="warning" /></span>
          <h3>Didn't catch it</h3>
          <p class="nf-lede">{lr.error}</p>
          <button class="nf-primary" onclick={runRow}>Try again{lr.mode !== "off" && lr.t > ac.min ? ` from ${lr.t}°` : ""}</button>
        {/if}
      </div>
    {/if}
  </div>
</div>
