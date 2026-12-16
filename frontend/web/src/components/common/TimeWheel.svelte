<script>
  // Picking a time the way an alarm clock does: wheels for the hour, the minutes (in fives) and, where the phone
  // shows 12-hour time, AM or PM, spun with a finger and settling on the row in the middle.
  import Icon from "./Icon.svelte";

  let { title, hour = 3, minute = 0, done, cancel } = $props();
  const ROW = 44; // each row's height; matches the CSS
  const twelve = /h1[12]/.test(Intl.DateTimeFormat(undefined, { hour: "numeric" }).resolvedOptions().hourCycle || "");
  // svelte-ignore state_referenced_locally
  let h = $state(hour), m = $state(minute - (minute % 5));

  const hours = twelve ? [12, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11] : Array.from({ length: 24 }, (_, i) => i);
  const minutes = Array.from({ length: 12 }, (_, i) => i * 5);
  const halves = ["AM", "PM"];
  const pad = (n) => String(n).padStart(2, "0");

  // Where each wheel stands, from the time chosen.
  const hourIndex = () => (twelve ? h % 12 : h);
  const half = () => (h >= 12 ? 1 : 0);

  let wheels = $state({});
  // A tapped wheel is still turning to its row: a slow frame mid-turn mustn't read the row it's passing.
  const turning = {};
  function settle(which, el) {
    if (turning[which] != null) {
      if (Math.abs(el.scrollTop - turning[which]) > 2) return;
      turning[which] = null;
      return; // the tap already chose it
    }
    const i = Math.max(0, Math.round(el.scrollTop / ROW));
    if (which === "hour") h = twelve ? (i % 12) + (h >= 12 ? 12 : 0) : Math.min(23, i);
    if (which === "minute") m = Math.min(55, i * 5);
    if (which === "half") h = (h % 12) + (Math.min(1, i) ? 12 : 0);
  }
  // A wheel settles once it stops moving.
  const timers = {};
  function scrolled(which, ev) {
    clearTimeout(timers[which]);
    const el = ev.currentTarget;
    timers[which] = setTimeout(() => settle(which, el), 90);
  }
  function place(el, which) {
    const i = which === "hour" ? hourIndex() : which === "minute" ? m / 5 : half();
    requestAnimationFrame(() => (el.scrollTop = i * ROW));
  }
  // A tapped row is chosen at once; the wheel then turns to it.
  function tap(which, i) {
    if (which === "hour") h = twelve ? (i % 12) + (h >= 12 ? 12 : 0) : i;
    if (which === "minute") m = i * 5;
    if (which === "half") h = (h % 12) + (i ? 12 : 0);
    const el = wheels[which];
    if (!el) return;
    clearTimeout(timers[which]);
    turning[which] = i * ROW;
    el.scrollTo({ top: i * ROW, behavior: "smooth" });
  }
  const label = $derived(new Date(2000, 0, 1, h, m).toLocaleTimeString(undefined, { hour: "numeric", minute: "2-digit" }));
</script>

<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
<div class="scrim dash-scrim" onclick={(ev) => { if (ev.target === ev.currentTarget) cancel(); }}>
  <div class="dash-sheet tw" role="dialog" aria-modal="true" aria-label={title}>
    <div class="tw-bar">
      <button class="tw-text" onclick={cancel}>Cancel</button>
      <b>{title}</b>
      <button class="tw-text tw-done" onclick={() => done(h, m)}>Done</button>
    </div>
    <div class="tw-wheels" aria-label="Time: {label}">
      <span class="tw-band" aria-hidden="true"></span>
      <div class="tw-wheel" bind:this={wheels.hour} use:place={"hour"} onscroll={(ev) => scrolled("hour", ev)} onpointerdown={() => (turning["hour"] = null)} role="listbox" aria-label="Hour">
        {#each hours as x, i (x)}<button class="tw-item" class:on={hourIndex() === i} role="option" aria-selected={hourIndex() === i} onclick={() => tap("hour", i)}>{twelve ? x : pad(x)}</button>{/each}
      </div>
      <div class="tw-colon" aria-hidden="true">:</div>
      <div class="tw-wheel" bind:this={wheels.minute} use:place={"minute"} onscroll={(ev) => scrolled("minute", ev)} onpointerdown={() => (turning["minute"] = null)} role="listbox" aria-label="Minutes">
        {#each minutes as x, i (x)}<button class="tw-item" class:on={m === x} role="option" aria-selected={m === x} onclick={() => tap("minute", i)}>{pad(x)}</button>{/each}
      </div>
      {#if twelve}
        <div class="tw-wheel tw-half" bind:this={wheels.half} use:place={"half"} onscroll={(ev) => scrolled("half", ev)} onpointerdown={() => (turning["half"] = null)} role="listbox" aria-label="AM or PM">
          {#each halves as x, i (x)}<button class="tw-item" class:on={half() === i} role="option" aria-selected={half() === i} onclick={() => tap("half", i)}>{x}</button>{/each}
        </div>
      {/if}
    </div>
    <p class="tw-note"><Icon name="info" />Runs at {label}, in this phone's time zone.</p>
  </div>
</div>
