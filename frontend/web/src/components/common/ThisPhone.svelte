<script>
  // This device, lent to the NAS (in the Android app): idle, on Wi-Fi (never mobile data), it converts films an older
  // Chromecast can't play, each one it can finish in half an hour. Its person picks the battery level below which it
  // starts none while charging, and the internet speed below which fetching or sending waits; and sees what it did.
  import { app, appCan } from "../../helpers/state.svelte.js";
  import { get, openLayer } from "../../helpers/state.svelte.js";
  import Icon from "./Icon.svelte";

  const LEVELS = [30, 35, 40, 45, 50];
  const SPEEDS = [1, 1.25, 1.5];
  let info = $state(appCan("lending") ? JSON.parse(app.lending()) : null);
  let done = $state(null);
  if (info?.joined) {
    get("api/helpers")
      .then((r) => (done = r.mine?.find((x) => x.id === info.id)?.done ?? 0))
      .catch(() => {});
  }

  // Each choice opens as a small picker, not a row of buttons.
  const pick = (title, list, label, set) => openLayer("sheet", { title, items: list.map((n) => ({ label: label(n), run: () => set(n) })) });

  function setLevel(n) {
    app.setLendBattery(n);
    info = { ...info, battery: n };
  }

  function setSlow(n) {
    app.setLendSlow(n);
    info = { ...info, slow: n };
  }
</script>

{#if info?.joined}
  <div class="ms-sec">{info.hasBattery === false ? "This device" : "This phone"}</div>
  <div class="ms-grp">
    <div class="ms-r"><span class="ms-ic"><Icon name="video" /></span><span class="ms-t"><span class="ms-nm">Helping V-alt</span>
      <span class="ms-sub">Converts when idle on Wi-Fi{done ? ` · ${done} done` : ""}</span></span></div>
    {#if info.hasBattery !== false}
      <button class="ms-r" aria-label="Battery level" onclick={() => pick("Battery at least", LEVELS, (n) => `${n}%`, setLevel)}>
        <span class="ms-ic"></span><span class="ms-t"><span class="ms-nm">Battery at least</span></span><span class="ms-v">{info.battery}%</span><span class="chev"><Icon name="next" /></span></button>
    {/if}
    {#if appCan("setLendSlow")}
      <button class="ms-r" aria-label="Internet speed" onclick={() => pick("Pause below", SPEEDS, (n) => `${n} Mb/s`, setSlow)}>
        <span class="ms-ic"></span><span class="ms-t"><span class="ms-nm">Pause below</span></span><span class="ms-v">{info.slow ?? 1} Mb/s</span><span class="chev"><Icon name="next" /></span></button>
    {/if}
  </div>
{/if}
