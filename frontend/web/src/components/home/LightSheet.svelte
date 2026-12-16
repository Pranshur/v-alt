<script>
  // One light, as Apple Home shows one: a tall slider for how bright it is, filled with what the light shows, then
  // whites and colours, and (a strip) its colours along it, edited right there: add a colour and it's a mix, each
  // part picked by a tap, split or blended, still or moving. Then its scenes. Any colour, the light's own effects and
  // the strip's length open in place of the rows, with a way back. Changes are sent as they happen, a few
  // times a second at most.
  import Icon from "../common/Icon.svelte";
  import { askName } from "../../helpers/state.svelte.js";
  import { failed, post, toast } from "../../helpers/state.svelte.js";
  import { EFFECTS, MOTIONS, PRESETS, WHITES, period, sameLook, stripCSS } from "../../helpers/logic.js";
  import { tick } from "../../helpers/state.svelte.js";

  let { light, state: initial, saved = [], owner = true, close, changed, rename, savedChanged } = $props();
  // svelte-ignore state_referenced_locally
  const strip = initial.model === 163; // an addressable strip: each LED its own colour
  // svelte-ignore state_referenced_locally
  let on = $state(!!initial.on), level = $state(initial.brightness || 100);
  // What it shows now: a look, or one colour.
  // svelte-ignore state_referenced_locally
  let shown = $state(initial.look ? { ...initial.look } : { colours: [pureHex(initial.rgb || "#ffffff")] });
  // The mix being made.
  // svelte-ignore state_referenced_locally
  let mix = $state(initial.look?.colours?.length > 1 && !initial.look.effect ? { colours: [...initial.look.colours], blend: !!initial.look.blend, motion: initial.look.motion || "still", speed: initial.look.speed || 50 } : { colours: ["#ff2a1f", "#0a6dff"], blend: false, motion: "still", speed: 50 });
  let slot = $state(0);
  let editingSaved = $state(false);
  let view = $state("main"); // or "wheel" (any colour), "mix", "own" (the light's own effects), "strip" (its length)
  let wheelFor = $state("light"); // the wheel picks the light's colour, or the mix's chosen part

  function pureHex(hex) {
    const n = parseInt(hex.slice(1), 16), r = (n >> 16) & 255, g = (n >> 8) & 255, b = n & 255, m = Math.max(r, g, b, 1);
    return "#" + [r, g, b].map((x) => Math.round((x * 255) / m).toString(16).padStart(2, "0")).join("");
  }
  const isOne = (l) => !l.effect && l.colours?.length === 1 && (!l.motion || l.motion === "still");
  const single = $derived(isOne(shown) ? shown.colours[0] : null);

  // Sending: at most every 180 ms while something moves, and the last value always.
  let timer = null, pending = null, sending = false;
  function send(change, replace = false) {
    pending = replace ? change : { ...pending, ...change };
    if (timer || sending) return;
    timer = setTimeout(flush, 180);
  }
  async function flush() {
    timer = null;
    if (!pending) return;
    const c = pending;
    pending = null;
    sending = true;
    try { changed(await post("api/home/light", { light: light.id, ...c })); } catch (err) { failed(err); }
    sending = false;
    if (pending) timer = setTimeout(flush, 60);
  }
  // Showing something: one colour as a colour, anything else as a look.
  function show(look) {
    shown = look;
    // A look of several colours is the mix being edited, so its parts can be changed right away.
    if (!look.effect && look.colours?.length > 1) {
      mix = { colours: [...look.colours], blend: !!look.blend, motion: look.motion || "still", speed: look.speed || 50 };
      slot = Math.min(slot, look.colours.length - 1);
    }
    on = true;
    if (isOne(look)) send({ rgb: look.colours[0], brightness: level }, true);
    else send({ look: { ...look }, brightness: level }, true);
  }
  const sendLevel = () => (single ? send({ rgb: single, brightness: level }, true) : send({ look: { ...shown }, brightness: level }, true));
  function setOn(v) { tick(); on = v; send({ power: v }); }

  // Brightness: dragged along, or stepped with the keys.
  let bar = $state(), dragging = false;
  // Dragged like Apple Home's: up and down from where the finger lands, not jumping to it.
  let from = null;
  function down(ev) {
    dragging = true;
    bar.setPointerCapture(ev.pointerId);
    from = { y: ev.clientY, level: on ? level : 0 };
  }
  function move(ev) {
    if (!dragging || !from) return;
    const h = bar.getBoundingClientRect().height;
    const next = Math.max(1, Math.min(100, Math.round(from.level + ((from.y - ev.clientY) / h) * 100)));
    if (next === level && on) return;
    if (Math.floor(next / 10) !== Math.floor(level / 10) || next === 1 || next === 100) tick();
    level = next;
    on = true;
    sendLevel();
  }
  const up = () => (dragging = false);
  function key(ev) {
    const step = { ArrowUp: 5, ArrowRight: 5, ArrowDown: -5, ArrowLeft: -5 }[ev.key];
    if (!step) return;
    ev.preventDefault();
    level = Math.max(1, Math.min(100, level + step));
    on = true;
    sendLevel();
  }

  // The wheel: around for the colour, out from the middle for how deep it is.
  let disc = $state(), spinning = false;
  const toHex = (h, s) => {
    const f = (n) => { const k = (n + h / 60) % 6; return 1 - s * Math.max(0, Math.min(k, 4 - k, 1)); };
    return "#" + [f(5), f(3), f(1)].map((x) => Math.round(x * 255).toString(16).padStart(2, "0")).join("");
  };
  function knobFor(hex) {
    const n = parseInt(hex.slice(1), 16), r = ((n >> 16) & 255) / 255, g = ((n >> 8) & 255) / 255, b = (n & 255) / 255;
    const mx = Math.max(r, g, b), mn = Math.min(r, g, b), d = mx - mn;
    let h = 0;
    if (d) h = mx === r ? ((g - b) / d) % 6 : mx === g ? (b - r) / d + 2 : (r - g) / d + 4;
    const sat = mx ? d / mx : 0, ang = ((h * 60 - 90) * Math.PI) / 180;
    return { x: 0.5 + (Math.cos(ang) * sat) / 2, y: 0.5 + (Math.sin(ang) * sat) / 2 };
  }
  // Several colours showing, not one of the light's own effects: a mix, its parts editable.
  const mixing = $derived(!shown.effect && (shown.colours?.length || 0) > 1);
  const toMix = $derived(view === "wheel" ? wheelFor === "mix" : mixing);
  const editing = $derived(toMix ? mix.colours[slot] : single || "#ffffff");
  const knob = $derived(knobFor(editing));
  // The colour's place round the wheel, in degrees, for screen readers.
  const hue = $derived(Math.round(((Math.atan2(knob.y - 0.5, knob.x - 0.5) * 180) / Math.PI + 450) % 360));
  function wheelAt(ev) {
    const r = disc.getBoundingClientRect();
    const dx = ev.clientX - (r.left + r.width / 2), dy = ev.clientY - (r.top + r.height / 2);
    const rad = r.width / 2, d = Math.min(Math.hypot(dx, dy), rad);
    const hue = ((Math.atan2(dy, dx) * 180) / Math.PI + 90 + 360) % 360;
    pick(toHex(hue, d / rad));
  }
  // A colour picked: the light's, or the mix's chosen part.
  function pick(c) {
    if (toMix) {
      mix.colours[slot] = c;
      show({ ...mix, colours: [...mix.colours] });
    } else show({ colours: [c] });
  }

  // The mix: how many colours, each one, split or blended, and how it moves.
  const NEXT = ["#ff2a1f", "#0a6dff", "#2bd45a", "#ffd400", "#9b4dff", "#ff8a00"];
  function parts(n) {
    const c = mix.colours.slice(0, n);
    while (c.length < n) c.push(NEXT.find((x) => !c.includes(x)) || "#ffffff");
    mix.colours = c;
    slot = Math.min(slot, n - 1);
    show({ ...mix, colours: [...c] });
  }
  // One colour becomes two (the second a colour not yet in it), and so on up to six; down to one again.
  function addColour() {
    tick();
    if (!mixing) {
      const first = single || "#ffffff";
      mix = { colours: [first, NEXT.find((x) => x !== first)], blend: false, motion: "still", speed: 50 };
      slot = 1;
      show({ ...mix, colours: [...mix.colours] });
    } else if (mix.colours.length < 6) {
      parts(mix.colours.length + 1);
      slot = mix.colours.length - 1;
    }
  }
  function removeColour() {
    tick();
    if (!mixing) return;
    if (mix.colours.length > 2) {
      const c = mix.colours.filter((_, i) => i !== slot);
      slot = Math.max(0, slot - 1);
      mix.colours = c;
      show({ ...mix, colours: [...c] });
    } else show({ colours: [mix.colours[slot === 0 ? 1 : 0]] });
  }
  function setMix(change) {
    Object.assign(mix, change);
    show({ ...mix, colours: [...mix.colours] });
  }

  // Effects: ready-made looks, and the light's own, numbered.
  // svelte-ignore state_referenced_locally
  let own = $state(initial.look?.effect || 1);
  // svelte-ignore state_referenced_locally
  let fxSpeed = $state(initial.look?.speed || 50);
  const fxOn = (e) => sameLook(e, shown);
  function runOwn(n) { own = ((n - 1 + 100) % 100) + 1; show({ effect: own, speed: fxSpeed }); }
  function fxSpeedTo(v) {
    fxSpeed = v;
    if (shown.effect || (shown.motion && shown.motion !== "still")) show({ ...shown, speed: v });
  }

  // What it shows, in words, for under its name.
  const showing = $derived.by(() => {
    const s = saved.find((x) => sameLook(lookOf(x), shown));
    if (s) return s.name;
    const e = EFFECTS.find((x) => sameLook(x, shown));
    if (e) return e.name;
    if (shown.effect) return `Effect ${shown.effect}`;
    if (shown.colours?.length > 1) return `Mix of ${shown.colours.length}`;
    return "";
  });
  // The colour the sheet glows in: the light's, or the middle of what it shows.
  const glow = $derived(single || (shown.effect ? "#7a5cff" : shown.colours?.[Math.floor((shown.colours.length - 1) / 2)]) || "#ffffff");
  const moving = $derived(!!shown.effect || (shown.motion && shown.motion !== "still"));
  // The look drawn up the slider rather than along the strip.
  const upward = (css) => css.replace("90deg", "0deg");

  function openWheel(target) { wheelFor = target; view = "wheel"; }


  // Saving what's showing, to come back to on any light.
  function save() {
    const look = { colours: shown.colours ? [...shown.colours] : undefined, blend: shown.blend, motion: shown.motion, speed: shown.speed, effect: shown.effect };
    const fx = EFFECTS.find((e) => sameLook(e, look));
    askName({
      title: "Save this look", initial: fx?.name || (look.effect ? `Effect ${look.effect}` : look.colours?.length === 1 ? "My colour" : "My mix"), action: "Save",
      submit: async (name) => {
        const s = await post("api/home/saved", { name: name.trim(), ...look });
        savedChanged([...saved, s]);
        toast(`${s.name} saved`);
      },
    });
  }
  async function unsave(s) {
    try { await post("api/home/remove", { id: s.id }); savedChanged(saved.filter((x) => x.id !== s.id)); } catch (err) { failed(err); }
  }
  const lookOf = (s) => ({ colours: s.colours, blend: s.blend, motion: s.motion, speed: s.speed, effect: s.effect });

  // The strip's length: its last LED lights red, moved until it's the last one there is.
  // svelte-ignore state_referenced_locally
  let pixels = $state(initial.pixels || 0);
  let lenTimer = null;
  function lengthTo(n) {
    pixels = Math.max(1, Math.min(300, n));
    clearTimeout(lenTimer);
    lenTimer = setTimeout(async () => { try { changed(await post("api/home/light", { light: light.id, pixels })); } catch (err) { failed(err); } }, 350);
  }
  function lengthDone() { view = "main"; show(shown); }
</script>

<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
<div class="scrim dash-scrim" onclick={(ev) => { if (ev.target === ev.currentTarget) close(); }}>
  <div class="dash-sheet lk" class:strip class:lit={on} style:--glow={glow} role="dialog" aria-modal="true" aria-label={light.name}>
    <div class="lk-head">
      {#if view === "main"}
        <div class="lk-title">
          {#if owner}<button class="lk-name" onclick={rename}>{light.name}</button>{:else}<b class="lk-name">{light.name}</b>{/if}
          <span class="lk-state">{on ? `${level}%${showing ? ` · ${showing}` : ""}` : "Off"}</span>
        </div>
        {#if strip && owner}<button class="round" aria-label="Strip length" onclick={() => { view = "strip"; lengthTo(pixels || 72); }}><Icon name="gear" /></button>{/if}
        <button class="round lk-power" class:on aria-label="{light.name} on" aria-pressed={on} onclick={() => setOn(!on)}><Icon name="power" /></button>
      {:else}
        <button class="round" aria-label="Back" onclick={() => (view === "strip" ? lengthDone() : (view = "main"))}><Icon name="back" /></button>
        <b class="lk-name lk-sub">{{ wheel: "Any colour", own: "Built-in effects", strip: "Strip length" }[view]}</b>
      {/if}
      <button class="round" aria-label="Close" onclick={close}><Icon name="close" /></button>
    </div>

    {#if view === "main"}
      <!-- How bright, filled with what it shows -->
      <div class="lk-level" bind:this={bar} class:off={!on} role="slider" tabindex="0" aria-label="Brightness" aria-valuemin="1" aria-valuemax="100" aria-valuenow={level} aria-valuetext={on ? `${level}%` : "Off"}
        onpointerdown={down} onpointermove={move} onpointerup={up} onpointercancel={up} onkeydown={key}>
        <i class="lk-strip m-{shown.effect ? 'flow' : shown.motion || 'still'}" style:height="{on ? level : 0}%" style:--bg={upward(stripCSS(shown))} style:--t={period(shown.speed)}></i>
        <span class="lk-pct">{on ? `${level}%` : "Off"}</span>
        <span class="lk-sun" class:dark={on && level > 14 && (single || "").toLowerCase() !== "#000000"}><Icon name="sun" /></span>
      </div>

      <p class="lk-label">{mixing ? `Colour ${slot + 1} of ${mix.colours.length}` : "Colour"}</p>
      <div class="lk-dots" role="radiogroup" aria-label="Colour">
        <button class="ls-dot ls-spectrum" aria-label="Any colour" onclick={() => openWheel(mixing ? "mix" : "light")}></button>
        {#each WHITES as [c, name] (c)}
          <button class="ls-dot ls-white" class:on={editing.toLowerCase() === c} role="radio" aria-checked={editing.toLowerCase() === c} aria-label={name} style:--d={c} onclick={() => { tick(); pick(c); }}>{#if editing.toLowerCase() === c}<Icon name="check" />{/if}</button>
        {/each}
        <i class="lk-gap" aria-hidden="true"></i>
        {#each PRESETS.filter((c) => c !== "#ffd9a0" && !WHITES.some(([w]) => w === c)) as c (c)}
          <button class="ls-dot" class:on={editing.toLowerCase() === c} role="radio" aria-checked={editing.toLowerCase() === c} aria-label={c} style:--d={c} onclick={() => { tick(); pick(c); }}>{#if editing.toLowerCase() === c}<Icon name="check" />{/if}</button>
        {/each}
      </div>

      {#if strip}
        <!-- Its colours along it: tap a part to change it; + makes it a mix -->
        <div class="lk-mix-row">
          {#if mixing}
            <div class="lk-parts m-{mix.motion}" role="radiogroup" aria-label="Which colour to change" style:--t={period(mix.speed)}>
              {#each mix.colours as c, i (i)}
                <button class="lk-slot" class:on={slot === i} role="radio" aria-checked={slot === i} aria-label="Colour {i + 1}" style:--d={c} onclick={() => { tick(); slot = i; }}></button>
              {/each}
            </div>
            <button class="round lk-step" aria-label="Remove this colour" onclick={removeColour}><Icon name="minus" /></button>
          {:else}
            <div class="lk-parts lk-one" aria-hidden="true"><span class="lk-slot" style:--d={shown.effect ? "linear-gradient(90deg, #ff0000, #ffe600, #22e05a, #00c8ff, #2f5bff, #b03dff)" : single || glow}></span></div>
          {/if}
          <button class="round lk-step" aria-label="Add a colour" disabled={mixing && mix.colours.length >= 6} onclick={addColour}><Icon name="plus" /></button>
        </div>
        {#if mixing}
          <div class="lk-style">
            <div class="seg" role="radiogroup" aria-label="Split or blend">
              <button role="radio" aria-checked={!mix.blend} onclick={() => setMix({ blend: false })}>Split</button>
              <button role="radio" aria-checked={mix.blend} onclick={() => setMix({ blend: true })}>Blend</button>
            </div>
            <div class="seg" role="radiogroup" aria-label="How it moves">
              {#each MOTIONS as [id, label] (id)}<button role="radio" aria-checked={mix.motion === id} onclick={() => setMix({ motion: id })}>{label}</button>{/each}
            </div>
          </div>
        {/if}
        {#if moving}
          <label class="lk-speed"><Icon name="bolt" /><input type="range" min="1" max="100" aria-label="Speed" value={shown.speed || fxSpeed} oninput={(ev) => (mixing ? setMix({ speed: +ev.currentTarget.value }) : fxSpeedTo(+ev.currentTarget.value))} /></label>
        {/if}
      {/if}

      {#if strip}
        <div class="lk-row lk-scenes-head"><p class="lk-label">Scenes</p>{#if saved.length}<button class="lk-link" onclick={() => (editingSaved = !editingSaved)}>{editingSaved ? "Done" : "Edit"}</button>{/if}</div>
        <div class="lk-fx" role="radiogroup" aria-label="Scenes">
          {#each saved as s (s.id)}
            <div class="lk-keep">
              <button class="lk-card lk-scene" class:on={sameLook(lookOf(s), shown)} role="radio" aria-checked={sameLook(lookOf(s), shown)} onclick={() => { tick(); show(lookOf(s)); }}>
                <i class="lk-mini m-{s.effect ? 'flow' : s.motion || 'still'}" style:--bg={stripCSS(lookOf(s))} style:--t={period(s.speed)}></i>
                <span>{s.name}</span>{#if sameLook(lookOf(s), shown)}<b class="lk-tick"><Icon name="check" /></b>{/if}
              </button>
              {#if editingSaved}<button class="lk-x" aria-label="Remove {s.name}" onclick={() => unsave(s)}><Icon name="close" /></button>{/if}
            </div>
          {/each}
          {#each EFFECTS as e (e.name)}
            <button class="lk-card lk-scene" class:on={fxOn(e)} role="radio" aria-checked={fxOn(e)} onclick={() => { tick(); show({ colours: e.colours, blend: e.blend, motion: e.motion, speed: e.speed || fxSpeed }); }}>
              <i class="lk-mini m-{e.motion || 'still'}" style:--bg={stripCSS(e)} style:--t={period(e.speed)}></i>
              <span>{e.name}</span>{#if fxOn(e)}<b class="lk-tick"><Icon name="check" /></b>{/if}
            </button>
          {/each}
          <button class="lk-card lk-own-card" class:on={!!shown.effect} onclick={() => (view = "own")}>
            <i class="lk-mini lk-glyph"><Icon name="bolt" /></i>
            <span>Built-in</span>
          </button>
          <button class="lk-card lk-own-card lk-save" onclick={save}>
            <i class="lk-mini lk-glyph"><Icon name="plus" /></i>
            <span>Save this</span>
          </button>
        </div>
      {/if}

    {:else if view === "wheel"}
      <div class="lk-pane">
        <div class="lk-preview" style:background={editing}></div>
        <div class="lk-wheel" bind:this={disc} role="slider" tabindex="0" aria-label="Colour wheel" aria-valuemin="0" aria-valuemax="359" aria-valuenow={hue} aria-valuetext={editing}
          onpointerdown={(ev) => { spinning = true; disc.setPointerCapture(ev.pointerId); wheelAt(ev); }}
          onpointermove={(ev) => { if (spinning) wheelAt(ev); }} onpointerup={() => (spinning = false)} onpointercancel={() => (spinning = false)}>
          <i class="ls-knob" style:left="{knob.x * 100}%" style:top="{knob.y * 100}%" style:background={editing}></i>
        </div>
        <button class="nf-primary" onclick={() => (view = "main")}>Done</button>
      </div>

    {:else if view === "own"}
      <div class="lk-len lk-pane">
        <p class="lk-lede">The light's own effects, by number. Step through them to find one you like.</p>
        <div class="lk-stepper">
          <button class="round" aria-label="Previous effect" onclick={() => runOwn(own - 1)}><Icon name="back" /></button>
          <span class="lk-count" aria-live="polite"><b>{own}</b><small>of 100</small></span>
          <button class="round" aria-label="Next effect" onclick={() => runOwn(own + 1)}><Icon name="next" /></button>
        </div>
        <label class="lk-speed"><span>Speed</span><input type="range" min="1" max="100" value={fxSpeed} oninput={(ev) => fxSpeedTo(+ev.currentTarget.value)} /></label>
        <button class="nf-primary" onclick={() => (view = "main")}>Done</button>
      </div>

    {:else}
      <div class="lk-len lk-pane">
        <p class="lk-lede">The last LED is lit red. Change the number until the red one is the very last on your strip.</p>
        <div class="lk-stepper">
          <button class="round" aria-label="One fewer" onclick={() => lengthTo(pixels - 1)}><Icon name="minus" /></button>
          <span class="lk-count" aria-live="polite"><b>{pixels}</b><small>LEDs</small></span>
          <button class="round" aria-label="One more" onclick={() => lengthTo(pixels + 1)}><Icon name="plus" /></button>
        </div>
        <div class="lk-jumps">{#each [-10, -5, 5, 10] as d (d)}<button class="lk-chip" onclick={() => lengthTo(pixels + d)}>{d > 0 ? "+" : "−"}{Math.abs(d)}</button>{/each}</div>
        <button class="nf-primary" onclick={lengthDone}>Done</button>
      </div>
    {/if}
  </div>
</div>
