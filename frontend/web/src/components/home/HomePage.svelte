<script>
  // The house: lights to tap on and off (and their colour and brightness), the buttons learned from the remotes
  // the Broadlink can send, and schedules. The NAS talks to the devices on the home network; this page asks it.
  import Skeleton from "../common/Skeleton.svelte";
  import SettingsButton from "../common/SettingsButton.svelte";
  import Icon from "../common/Icon.svelte";
  import TimeWheel from "../common/TimeWheel.svelte";
  import LightSheet from "./LightSheet.svelte";
  import ACSheet from "./ACSheet.svelte";
  let acOpen = $state(null); // { ac, setup }
  const acLine = (a) => (a.state.power ? `${{ cool: "Cool", dry: "Dry", fan: "Fan", auto: "Auto", heat: "Heat" }[a.state.mode]} · ${a.state.temp}°` : "Off");
  // The AC tile's − and +: one degree, sent as the code for the whole new state.
  async function acStep(a, d) {
    const temp = Math.max(a.min, Math.min(a.max, a.state.temp + d));
    if (temp === a.state.temp) return;
    tick();
    try {
      const next = await post("api/home/ac/set", { ac: a.id, ...a.state, temp });
      data.acs = data.acs.map((x) => (x.id === a.id ? next : x));
    } catch (err) { toast(err.message); }
  }
  async function acPower(a) {
    tick();
    busy = a.id;
    try {
      const next = await post("api/home/ac/set", { ac: a.id, ...a.state, power: !a.state.power });
      data.acs = data.acs.map((x) => (x.id === a.id ? next : x));
    } catch (err) { toast(err.message); }
    busy = "";
  }
  import { bytes, every, failed, get, leaving, post, toast, ui } from "../../helpers/state.svelte.js";
  import { hearPress } from "../../helpers/state.svelte.js";
  import { navigate, openLayer } from "../../helpers/state.svelte.js";
  import { askName } from "../../helpers/state.svelte.js";
  import { timeLabel } from "../../helpers/logic.js";
  import { EFFECTS, period, sameLook, stripCSS } from "../../helpers/logic.js";
  import { tick } from "../../helpers/state.svelte.js";

  let data = $state(null);
  let problem = $state("");
  let open = $state(null); // the light being adjusted: its id
  let learning = $state(null); // { remote, group, label, step: "name" | "listen" | "heard" | "failed", error }
  let scheduling = $state(null); // the schedule being made or changed
  let picking = $state(false); // the schedule's time wheels
  let busy = $state("");

  // The NAS, a device of the house like the others: how it is, and its page.
  let nas = $state(null);
  // Someone the house was shared with uses it; setting it up, and the NAS, are the owner's.
  const owner = $derived(ui.me?.role !== "member");
  const loadNas = () => owner && get("api/health").then((d) => (nas = d)).catch(() => {});
  loadNas();
  const nasLine = $derived.by(() => {
    const h = nas?.health;
    if (!h) return "";
    if (!nas.storage) return "Drive not connected";
    if (ui.alertLevel === "critical") return "Needs attention now";
    if (ui.alertLevel === "warning") return "Worth a look";
    return h.drive.total ? `All good · ${bytes(h.drive.free)} free` : "All good";
  });

  // How many lights are on, for the line under the title.
  const litCount = $derived((data?.lights || []).filter((_, i) => stateOf(i).on).length);
  const lookName = (st) => {
    const l = st.look;
    if (!l) return "";
    const named = EFFECTS.find((e) => sameLook(e, l))?.name || (data.saved || []).find((s) => sameLook(s, l))?.name;
    return `${named || (l.effect ? `Effect ${l.effect}` : `${l.colours.length} colours`)} · `;
  };
  // All lights off when any is on; otherwise all on.
  // One quiet line under the title: what's on, in words.
  const summary = $derived.by(() => {
    if (!data) return "";
    const parts = [];
    if (data.lights.length) parts.push(litCount ? `${litCount} ${litCount === 1 ? "light" : "lights"} on` : "Lights off");
    for (const a of data.acs || []) parts.push(a.state.power ? `${a.name.replace(/\s*AC$/i, "")} AC ${a.state.mode === "fan" ? "on fan" : a.state.mode === "turbo" ? "on turbo" : `at ${a.state.temp}°`}` : "AC off");
    return parts.join(" · ");
  });

  // +: everything that adds to the house, in one place, instead of empty sections on the page.
  function addMenu() {
    openLayer("sheet", {
      title: "Add",
      items: [
        ...(data?.remotes.length ? [{ icon: "remote", label: "Learn a button", run: () => startLearning() }] : []),
        ...(data?.remotes.length && !data.acs?.length ? [{ icon: "snow", label: "Add your AC", run: () => (acOpen = { ac: {}, setup: true }) }] : []),
        ...(data && (data.lights.length || data.buttons.length) ? [{ icon: "plus", label: "Add a schedule", run: newSchedule }] : []),
        { icon: "search", label: "Find devices", run: scan },
      ],
    });
  }

  async function allLights() {
    const power = litCount === 0;
    busy = "all";
    await Promise.all(data.lights.map((l) => setLight(l.id, { power })));
    busy = "";
  }

  async function refresh() {
    loadNas();
    try {
      data = await get("api/home"); problem = "";
    } catch (err) { problem = (!err.away && err.status && err.message) || "Home controls aren't answering."; }
  }
  refresh();
  $effect(() => every(15000, () => { if (!open && !learning && !scheduling) refresh(); }));
  const left = leaving();

  const stateOf = (i) => data?.states?.[i] || {};
  const groups = $derived.by(() => {
    const out = new Map();
    for (const b of data?.buttons || []) {
      const g = b.group || "Remote";
      if (!out.has(g)) out.set(g, []);
      out.get(g).push(b);
    }
    return [...out];
  });

  // Lights: a tap turns one on or off; the rest is in its sheet.
  async function setLight(id, change) {
    tick();
    busy = id;
    try {
      const st = await post("api/home/light", { light: id, ...change });
      const i = data.lights.findIndex((l) => l.id === id);
      if (i >= 0) data.states[i] = st;
    } catch (err) { failed(err); }
    busy = "";
  }
  const openLight = $derived(open ? data?.lights.find((l) => l.id === open) : null);
  const openState = $derived(open ? stateOf(data.lights.findIndex((l) => l.id === open)) : {});

  // Remotes: press a learned button.
  async function press(b) {
    tick();
    busy = b.id;
    try { await post("api/home/press", { button: b.id }); } catch (err) { failed(err); }
    setTimeout(() => { if (busy === b.id) busy = ""; }, 250);
  }

  // Learning a button: name it, then press it on the original remote, pointed at the Broadlink.
  function startLearning(group = "") {
    if (!data.remotes.length) { toast("No Broadlink was found on the home network."); return; }
    learning = { remote: data.remotes[0].id, group, label: "", step: "name" };
  }
  async function listen() {
    learning = { ...learning, step: "listen", error: "" };
    try {
      const st = await hearPress(learning.remote, () => learning?.step === "listen", { every: 1000, signal: left });
      if (st.state === "left") return;
      learning = st.state === "heard" ? { ...learning, step: "heard" } : { ...learning, step: "failed", error: st.error || "Nothing was heard. Point the remote at the Broadlink, close to it, and try again." };
    } catch (err) { if (err?.name !== "AbortError" && learning) learning = { ...learning, step: "failed", error: err.message }; }
  }
  async function tryIt() {
    try { await post("api/home/try", {}); toast("Sent. Did it work?"); } catch (err) { failed(err); }
  }
  async function keep() {
    try {
      await post("api/home/buttons", { remote: learning.remote, group: learning.group.trim() || "Remote", label: learning.label.trim() });
      toast(`${learning.label.trim()} saved`);
      learning = null;
      refresh();
    } catch (err) { failed(err); }
  }
  async function removeButton(b) {
    try { await post("api/home/remove", { id: b.id }); refresh(); } catch (err) { failed(err); }
  }
  let editing = $state(false); // remote buttons as a list: dragged into order, renamed, removed

  // Dragging a button by its handle: the row follows the finger, the others make room, and the new order is kept.
  let drag = $state(null); // { id, group, from, y0, dy, h }
  function dragStart(ev, b, group, index) {
    const row = ev.currentTarget.closest(".hm-erow");
    ev.currentTarget.setPointerCapture(ev.pointerId);
    drag = { id: b.id, group, from: index, y0: ev.clientY, dy: 0, h: row.getBoundingClientRect().height + 6 };
  }
  function dragMove(ev) { if (drag) drag = { ...drag, dy: ev.clientY - drag.y0 }; }
  const dragTo = (count) => (drag ? Math.max(0, Math.min(count - 1, drag.from + Math.round(drag.dy / drag.h))) : -1);
  async function dragEnd(buttons) {
    if (!drag) return;
    const to = dragTo(buttons.length), from = drag.from;
    drag = null;
    if (to === from) return;
    const ids = buttons.map((b) => b.id);
    ids.splice(to, 0, ids.splice(from, 1)[0]);
    // In place now, then kept on the NAS.
    const moved = data.buttons.filter((b) => ids.includes(b.id));
    const slots = data.buttons.map((b, i) => (ids.includes(b.id) ? i : -1)).filter((i) => i >= 0);
    slots.forEach((slot, k) => (data.buttons[slot] = moved.find((b) => b.id === ids[k])));
    try { await post("api/home/order", { ids }); } catch (err) { failed(err); refresh(); }
  }
  // Where each row sits while one is dragged: the dragged one under the finger, the others shifted out of its way.
  function shift(i, count) {
    if (!drag) return 0;
    if (i === drag.from) return drag.dy;
    const to = dragTo(count);
    if (drag.from < i && i <= to) return -drag.h;
    if (to <= i && i < drag.from) return drag.h;
    return 0;
  }
  function renameButton(b) {
    askName({ title: `Rename ${b.label}`, initial: b.label, action: "Save", submit: async (n) => { await post("api/home/rename", { id: b.id, name: n.trim() }); refresh(); } });
  }
  function regroup(b) {
    askName({ title: "Move to group", initial: b.group, action: "Move", submit: async (g) => { await post("api/home/rename", { id: b.id, name: b.label, group: g.trim() }); refresh(); } });
  }

  // Schedules.
  const DAYS = ["S", "M", "T", "W", "T", "F", "S"];
  const daysLabel = (d) => !d?.length || d.length === 7 ? "Every day" : d.length === 5 && [1, 2, 3, 4, 5].every((x) => d.includes(x)) ? "Weekdays" : d.length === 2 && d.includes(0) && d.includes(6) ? "Weekends" : d.map((x) => ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"][x]).join(", ");
  const actionLabel = (a) => {
    if (a.button) { const b = data?.buttons.find((x) => x.id === a.button); return b ? `${b.group} · ${b.label}` : "A button"; }
    const l = data?.lights.find((x) => x.id === a.light);
    return `${l?.name || "Light"} ${a.power === false ? "off" : "on"}`;
  };
  function newSchedule() {
    const light = data.lights[0]?.id || "";
    scheduling = { name: "", at: "19:00", days: [], enabled: true, kind: light ? "light" : "button", action: { light, power: true, button: data.buttons[0]?.id || "" } };
  }
  async function saveSchedule() {
    const s = scheduling;
    const action = s.kind === "light" ? { light: s.action.light, power: s.action.power } : { button: s.action.button };
    try {
      await post("api/home/schedule", { id: s.id, name: s.name.trim() || actionLabel(action), at: s.at, days: s.days, enabled: s.enabled, zone: Intl.DateTimeFormat().resolvedOptions().timeZone, action });
      scheduling = null;
      refresh();
    } catch (err) { failed(err); }
  }
  async function toggleSchedule(s) {
    try { await post("api/home/schedule", { ...s, enabled: !s.enabled }); refresh(); } catch (err) { failed(err); }
  }
  const hm = (at) => at.split(":").map(Number);

  async function scan() {
    busy = "scan";
    try {
      const r = await post("api/home/discover", {});
      toast(r.added ? `Found ${r.added} new ${r.added === 1 ? "device" : "devices"}` : "No new devices found");
      refresh();
    } catch (err) { failed(err); }
    busy = "";
  }
</script>

<header class="top">
  <div class="top-title"><h1>Home</h1></div>
  {#if owner}
    <button class="square" aria-label="Add" onclick={addMenu}><Icon name="plus" /></button>
  {/if}
  <SettingsButton />
</header>

{#if problem}
  <p class="nd-note">{problem}</p>
{/if}

<!-- How the house is, in one quiet line; all the lights off from here -->
{#if data && summary}
  <p class="hm-summary"><span>{summary}</span>{#if litCount}<button onclick={allLights} disabled={busy === "all"}>All off</button>{/if}</p>
{/if}

<!-- Every device a tile, two to a row: the icon turns it on or off, the rest opens it. One that's on lights up. -->
<div class="hm-tiles">
  {#if data}
    {#each data.lights as l, i (l.id)}
      {@const st = stateOf(i)}
      <div class="hm-tile hm-light" class:on={st.on} style:--glow={st.on ? st.rgb : "transparent"} style:--look={st.on ? stripCSS(st.look || { colours: [st.rgb] }) : "transparent"}>
        <button class="hm-hit" aria-label="{l.name}: brightness and colour" disabled={!st.reachable} onclick={() => (open = l.id)}></button>
        <button class="hm-bulb" aria-label="Turn {l.name} {st.on ? 'off' : 'on'}" disabled={!st.reachable || busy === l.id} onclick={() => setLight(l.id, { power: !st.on })}><Icon name="bulb" /></button>
        <span class="hm-text"><b>{l.name}</b><span class="hm-sub">{!st.reachable ? "Not answering" : st.on ? `${lookName(st)}${st.brightness}%` : "Off"}</span></span>
        {#if st.on}<i class="hm-look m-{st.look?.effect ? 'flow' : st.look?.motion || 'still'}" style:--t={period(st.look?.speed)}></i>
          <!-- Brightness, right on the tile: drag, and it's sent when you let go. -->
          <input class="hm-dim" type="range" min="5" max="100" value={st.brightness} aria-label="{l.name} brightness" style:--v="{st.brightness}%"
            oninput={(ev) => ev.currentTarget.style.setProperty("--v", ev.currentTarget.value + "%")}
            onchange={(ev) => setLight(l.id, { brightness: +ev.currentTarget.value })} />
        {/if}
      </div>
    {/each}
    {#each data.acs || [] as a (a.id)}
      <div class="hm-tile ac-tile" class:on={a.state.power}>
        <button class="hm-hit" aria-label="{a.name}: temperature, mode and fan" onclick={() => (acOpen = { ac: a, setup: owner && !a.learned.length })}></button>
        <button class="hm-bulb" aria-label="Turn {a.name} {a.state.power ? 'off' : 'on'}" disabled={busy === a.id || !a.learned.length} onclick={() => acPower(a)}><Icon name="snow" /></button>
        <span class="hm-text"><b>{a.name}</b><span class="hm-sub">{a.learned.length ? acLine(a) : "Not set up yet"}</span></span>
        {#if a.state.power && a.state.mode !== "fan" && a.state.mode !== "turbo"}
          <span class="hm-step">
            <button aria-label="Cooler" disabled={a.state.temp <= a.min} onclick={() => acStep(a, -1)}><Icon name="minus" /></button>
            <b>{a.state.temp}°</b>
            <button aria-label="Warmer" disabled={a.state.temp >= a.max} onclick={() => acStep(a, 1)}><Icon name="plus" /></button>
          </span>
        {/if}
      </div>
    {/each}
  {/if}
  {#if owner}
    <button class="hm-tile hm-nas" class:warn={ui.alertLevel === "warning" || (nas && !nas.storage)} class:crit={ui.alertLevel === "critical"} onclick={() => navigate("#/nas")}>
      <span class="hm-bulb hm-nas-icon"><Icon name="drive" />{#if ui.alertLevel || ui.unread}<i class="dot {ui.alertLevel || 'unread'}"></i>{/if}</span>
      <span class="hm-text"><b>NAS</b><span class="hm-sub">{nasLine || "Checking…"}</span></span>
      <!-- how full the drive is, as a light's tile shows its brightness -->
      {#if nas?.storage && nas.health?.drive?.total}<i class="hm-look hm-fill" style:--used="{Math.round(100 - (100 * nas.health.drive.free) / nas.health.drive.total)}%"></i>{/if}
    </button>
  {/if}
</div>

{#if !data && !problem}
  <Skeleton kind="tiles" />
{:else if data}
  {#if data.buttons.length}
    <div class="hm-label hm-label-row"><span>Remotes</span>{#if owner && data.buttons.length}<button class="hm-edit" onclick={() => (editing = !editing)}>{editing ? "Done" : "Edit"}</button>{/if}</div>
    {#each groups as [group, buttons] (group)}
      <div class="hm-group">
        <p class="hm-gname">{group}</p>
        {#if editing}
          <div class="hm-elist">
            {#each buttons as b, i (b.id)}
              <div class="hm-erow" class:lifted={drag?.id === b.id} style:transform="translateY({shift(i, buttons.length)}px)">
                <button class="hm-eremove" aria-label="Remove {b.label}" onclick={() => removeButton(b)}><Icon name="close" /></button>
                <button class="hm-ename" onclick={() => renameButton(b)}><span>{b.label}</span><small>Rename</small></button>
                <button class="hm-emove" aria-label="Move {b.label} to another group" onclick={() => regroup(b)}>Group</button>
                <span class="hm-handle" role="button" tabindex="0" aria-label="Drag {b.label} to reorder"
                  onpointerdown={(ev) => dragStart(ev, b, group, i)} onpointermove={dragMove} onpointerup={() => dragEnd(buttons)} onpointercancel={() => dragEnd(buttons)}><Icon name="list" /></span>
              </div>
            {/each}
          </div>
        {:else}
          <div class="hm-buttons">
            {#each buttons as b (b.id)}
              <button class="hm-key" class:pressed={busy === b.id} onclick={() => press(b)}><span>{b.label}</span></button>
            {/each}
            {#if owner}<button class="hm-key hm-add" aria-label="Learn a {group} button" onclick={() => startLearning(group)}><Icon name="plus" /></button>{/if}
          </div>
        {/if}
      </div>
    {/each}
  {/if}

  {#if owner && data.schedules.length}
    <p class="hm-label">Schedules</p>
    <div class="nd-group hm-scheds">
      {#each data.schedules as s (s.id)}
        <div class="sheet-btn vs-static hm-sched">
          <button class="hm-sched-main" onclick={() => (scheduling = { ...s, kind: s.action.button ? "button" : "light", action: { light: s.action.light || data.lights[0]?.id, power: s.action.power ?? true, button: s.action.button || data.buttons[0]?.id } })}>
            <span class="bp-name"><span>{s.name}</span><small>{timeLabel(...hm(s.at))} · {daysLabel(s.days)} · {actionLabel(s.action)}</small></span>
          </button>
          <input type="checkbox" role="switch" class="switch" aria-label="{s.name} on" checked={s.enabled} onchange={() => toggleSchedule(s)} />
        </div>
      {/each}
    </div>
  {/if}

  {#if !data.lights.length && !data.remotes.length}
    <p class="nd-note">No lights or remotes were found on the home network. Make sure they're on, then tap the search button above.</p>
  {/if}
{/if}

<!-- A light's brightness and colour -->
{#if openLight}
  <LightSheet light={openLight} state={openState} saved={data.saved || []} {owner} savedChanged={(list) => (data.saved = list)} close={() => { open = null; refresh(); }}
    changed={(st) => { const i = data.lights.findIndex((l) => l.id === openLight.id); if (i >= 0) data.states[i] = st; }}
    rename={() => { const l = openLight; open = null; askName({ title: "Rename", initial: l.name, action: "Save", submit: async (n) => { await post("api/home/rename", { id: l.id, name: n.trim() }); refresh(); } }); }} />
{/if}

<!-- An AC -->
{#if acOpen}
  <ACSheet {owner} ac={acOpen.ac} remotes={data.remotes} startSetup={acOpen.setup} close={() => { acOpen = null; refresh(); }}
    changed={(a) => { const i = data.acs.findIndex((x) => x.id === a.id); if (i >= 0) data.acs[i] = a; else data.acs = [...data.acs, a]; }} />
{/if}

<!-- Learning a button -->
{#if learning}
  <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
  <div class="scrim dash-scrim" onclick={(ev) => { if (ev.target === ev.currentTarget && learning.step !== "listen") learning = null; }}>
    <div class="dash-sheet nf" role="dialog" aria-modal="true" aria-label="Learn a button">
      <div class="nf-bar"><span></span>{#if learning.step !== "listen"}<button class="round" aria-label="Close" onclick={() => (learning = null)}><Icon name="close" /></button>{/if}</div>
      {#if learning.step === "name"}
        <form class="nf-step" onsubmit={(ev) => { ev.preventDefault(); listen(); }}>
          <span class="nd-icon nf-icon"><Icon name="remote" /></span>
          <h3>Learn a button</h3>
          <p class="nf-lede">The Broadlink copies a button from the remote you already have. Name it first.</p>
          <div class="nd-group nf-fields">
            <label class="nf-field"><span>For</span><input bind:value={learning.group} placeholder="TV, AC, Set-top box" autocomplete="off" /></label>
            <label class="nf-field"><span>Button</span><input bind:value={learning.label} placeholder="Power, Volume up" autocomplete="off" /></label>
          </div>
          {#if data.remotes.length > 1}
            <div class="seg hm-which" role="radiogroup" aria-label="Which Broadlink">
              {#each data.remotes as r (r.id)}<button type="button" role="radio" aria-checked={learning.remote === r.id} onclick={() => (learning.remote = r.id)}>{r.name}</button>{/each}
            </div>
          {/if}
          <button class="nf-primary" type="submit" disabled={!learning.label.trim()}>Next</button>
        </form>
      {:else if learning.step === "listen"}
        <div class="nf-step nf-center" role="status">
          <span class="nf-ring"></span>
          <h3>Press {learning.label.trim()} now</h3>
          <p class="nf-lede">Point your {learning.group.trim() || "remote"} remote at the Broadlink, from close by, and press the button once.</p>
          <button class="pw-alt" onclick={() => (learning = { ...learning, step: "name" })}>Cancel</button>
        </div>
      {:else if learning.step === "heard"}
        <div class="nf-step nf-center">
          <span class="nf-done"><Icon name="check" /></span>
          <h3>Got it</h3>
          <p class="nf-lede">Try it to check it works on the {learning.group.trim() || "device"}, then save it.</p>
          <div class="hm-heard"><button class="btn-soft" onclick={tryIt}>Try it</button><button class="btn-soft" onclick={listen}>Learn again</button></div>
          <button class="nf-primary" onclick={keep}>Save {learning.label.trim()}</button>
        </div>
      {:else}
        <div class="nf-step nf-center">
          <span class="nf-done pw-fail"><Icon name="warning" /></span>
          <h3>Didn't catch it</h3>
          <p class="nf-lede">{learning.error}</p>
          <button class="nf-primary" onclick={listen}>Try again</button>
        </div>
      {/if}
    </div>
  </div>
{/if}

<!-- A schedule -->
{#if scheduling && !picking}
  <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
  <div class="scrim dash-scrim" onclick={(ev) => { if (ev.target === ev.currentTarget) scheduling = null; }}>
    <div class="dash-sheet nf" role="dialog" aria-modal="true" aria-label="Schedule">
      <div class="nf-bar"><span></span><button class="round" aria-label="Close" onclick={() => (scheduling = null)}><Icon name="close" /></button></div>
      <div class="nf-step">
        <h3>{scheduling.id ? "Schedule" : "New schedule"}</h3>
        <div class="nd-group nf-fields">
          <label class="nf-field"><span>Name</span><input bind:value={scheduling.name} placeholder="Evening lights" autocomplete="off" /></label>
          <div class="nf-field"><span>Time</span><button class="sch-time hm-time" onclick={() => (picking = true)}>{timeLabel(...hm(scheduling.at))}</button></div>
        </div>
        <div class="hm-days" role="group" aria-label="Days">
          {#each DAYS as d, i (i)}<button class:on={scheduling.days.includes(i)} aria-pressed={scheduling.days.includes(i)} onclick={() => (scheduling.days = scheduling.days.includes(i) ? scheduling.days.filter((x) => x !== i) : [...scheduling.days, i].sort())}>{d}</button>{/each}
        </div>
        <p class="nf-hint">{daysLabel(scheduling.days)}</p>
        <p class="nf-label">Do</p>
        {#if data.lights.length && data.buttons.length}
          <div class="seg hm-which" role="radiogroup" aria-label="What it does">
            <button role="radio" aria-checked={scheduling.kind === "light"} onclick={() => (scheduling.kind = "light")}>A light</button>
            <button role="radio" aria-checked={scheduling.kind === "button"} onclick={() => (scheduling.kind = "button")}>A remote button</button>
          </div>
        {/if}
        <div class="nd-group nf-fields">
          {#if scheduling.kind === "light"}
            <label class="nf-field"><span>Light</span><select class="hm-select" bind:value={scheduling.action.light}>{#each data.lights as l (l.id)}<option value={l.id}>{l.name}</option>{/each}</select></label>
            <div class="nf-field"><span>Turn</span><div class="seg"><button role="radio" aria-checked={scheduling.action.power} onclick={() => (scheduling.action.power = true)}>On</button><button role="radio" aria-checked={!scheduling.action.power} onclick={() => (scheduling.action.power = false)}>Off</button></div></div>
          {:else}
            <label class="nf-field"><span>Press</span><select class="hm-select" bind:value={scheduling.action.button}>{#each data.buttons as b (b.id)}<option value={b.id}>{b.group} · {b.label}</option>{/each}</select></label>
          {/if}
        </div>
        <button class="nf-primary" onclick={saveSchedule}>Save</button>
        {#if scheduling.id}<button class="pw-alt" onclick={async () => { await post("api/home/remove", { id: scheduling.id }); scheduling = null; refresh(); }}>Delete schedule</button>{/if}
      </div>
    </div>
  </div>
{/if}
{#if scheduling && picking}
  <TimeWheel title="Time" hour={hm(scheduling.at)[0]} minute={hm(scheduling.at)[1]} cancel={() => (picking = false)}
    done={(h, m) => { scheduling.at = `${String(h).padStart(2, "0")}:${String(m).padStart(2, "0")}`; picking = false; }} />
{/if}
