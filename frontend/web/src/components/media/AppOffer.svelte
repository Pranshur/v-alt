<script>
  // On an Android phone's browser: the app, which plays every film and series itself. In the app: its update, when
  // the NAS has a newer one. Put away for a month with the cross; iPhones never see it.
  import Icon from "../common/Icon.svelte";
  import { APK, app, appCan, appVersion, fromApp, inApp, latestApp, onAndroid } from "../../helpers/state.svelte.js";
  import { bytes } from "../../helpers/state.svelte.js";

  const KEY = "vault.appOffer";
  let latest = $state(null);
  let hidden = $state(true);
  try { hidden = Date.now() < Number(localStorage.getItem(KEY) || 0); } catch { hidden = false; }
  if (onAndroid) latestApp().then((a) => (latest = a));

  // Opens the installed app on this V-alt, giving it the address, so it needs no setting up.
  const openApp = `intent://connect?u=${encodeURIComponent(location.origin)}#Intent;scheme=valt;package=io.github.pranshur.valt;end`;
  const update = $derived(inApp && latest && latest.version > appVersion);
  // Apps up to 1.26 (version 27) were net.vault.app; from 1.27 the app is io.github.pranshur.valt, which Android treats
  // as a different app, so they can't update themselves into it: they're offered the new app to install beside them,
  // and the old one to remove after.
  const moved = $derived(update && appVersion <= 27 && latest.version >= 28);
  const show = $derived(!!latest && (update || (!inApp && !hidden)));
  // In the app (1.5 on): the update is downloaded and installed by the app itself, its progress shown here.
  const selfUpdate = appCan("installUpdate") && appVersion > 27;
  let updating = $state(null); // { state, pct }
  if (selfUpdate) fromApp("Update", (state, pct) => { updating = { state, pct }; });
  const updateLine = $derived(!updating ? "" : updating.state === "downloading" ? `Downloading · ${updating.pct}%`
    : updating.state === "allow" ? "Allow V-alt to install apps, then come back" : updating.state === "installing" ? "Installing…" : "Couldn't update. Try again.");
  function installUpdate() {
    updating = { state: "downloading", pct: 0 };
    app.installUpdate(new URL(APK, location.href).href);
  }

  function later() {
    hidden = true;
    try { localStorage.setItem(KEY, String(Date.now() + 30 * 864e5)); } catch { /* shown again next time */ }
  }
</script>

{#if show}
  <div class="app-offer" role="region" aria-label={update ? "App update" : "V-alt for Android"}>
    <span class="app-offer-icon"><Icon name="play" /></span>
    <span class="app-offer-text">
      <b>{moved ? "A new V-alt app" : update ? "A new version of the app" : "V-alt for Android"}</b>
      <small>{moved ? "Install it, then remove this one. Its offline downloads stay here." : updateLine || (update ? `Version ${latest.name} · ${bytes(latest.size)}` : "Every film and series plays on your phone, in full quality. No VLC needed.")}</small>
    </span>
    <span class="app-offer-acts">
      {#if update && selfUpdate}
        <button class="btn-soft small app-offer-get" disabled={updating && updating.state !== "failed" && updating.state !== "allow"} onclick={installUpdate}>{updating?.state === "failed" ? "Try again" : updating?.state === "allow" ? "Continue" : "Update"}</button>
      {:else}
        <a class="btn-soft small app-offer-get" href={APK} download="V-alt.apk">{moved ? "Get new app" : update ? "Update" : "Get the app"}</a>
      {/if}
      {#if !inApp}<a class="app-offer-open" href={openApp}>Open the app</a>{/if}
    </span>
    {#if !update}<button class="app-offer-x" aria-label="Not now" onclick={later}><Icon name="close" /></button>{/if}
  </div>
{/if}
