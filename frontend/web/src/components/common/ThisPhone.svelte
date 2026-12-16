<script>
  // This device, lent to the NAS (in the Android app): idle, on Wi-Fi (never mobile data), it converts films an older
  // Chromecast can't play, each one it can finish in half an hour. Its person picks the battery level below which it
  // starts none while charging, and the internet speed below which fetching or sending waits; and sees what it did.
  import { app, appCan } from "../../helpers/state.svelte.js";
  import { get } from "../../helpers/state.svelte.js";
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
  <h2 class="lib-row-title">{info.hasBattery === false ? "This device" : "This phone"}</h2>
  <div class="notes">
    <div class="note-item">
      <span class="person-badge share-badge"><Icon name="video" /></span>
      <span class="note-text">
        <span class="note-title">Helping V-alt</span>
        <span class="note-body">Converts films when idle on Wi-Fi{done ? ` · ${done} done` : ""}</span>
      </span>
    </div>
    {#if info.hasBattery !== false}
      <div class="note-item lend-level">
        <span class="note-text"><span class="note-title">Battery at least</span></span>
        <div class="seg small" role="radiogroup" aria-label="Battery level">
          {#each LEVELS as n (n)}<button role="radio" aria-checked={info.battery === n} onclick={() => setLevel(n)}>{n}%</button>{/each}
        </div>
      </div>
    {/if}
    {#if appCan("setLendSlow")}
      <div class="note-item lend-level">
        <span class="note-text"><span class="note-title">Pause below</span></span>
        <div class="seg small" role="radiogroup" aria-label="Internet speed, Mbit/s">
          {#each SPEEDS as n (n)}<button role="radio" aria-checked={(info.slow ?? 1) === n} onclick={() => setSlow(n)}>{n} Mb</button>{/each}
        </div>
      </div>
    {/if}
  </div>
{/if}

<style>
  .lend-level { align-items: center; }
</style>
