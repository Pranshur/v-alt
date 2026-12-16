<script>
  import Credits from "../common/Credits.svelte";
  import ThisPhone from "../common/ThisPhone.svelte";
  import { navigate } from "../../helpers/router.svelte.js";
  import { app, appCan, fromApp } from "../../helpers/app.js";
  import { onMount } from "svelte";
  import Icon from "../common/Icon.svelte";
  import Empty from "../common/Empty.svelte";
  import TempChart from "./TempChart.svelte";
  import { bytes, every, failed, get, leaving, poll, post, toast, ui } from "../../helpers/data.svelte.js";
  import { folderHash, goBack, openLayer } from "../../helpers/router.svelte.js";
  import { askNetDrives } from "../../helpers/netdrives.js";
  import { askConfirm, askName } from "../../helpers/actions.js";
  import { OFTEN, nextLabel, timeLabel } from "../../helpers/schedule.js";
  import TimeWheel from "../common/TimeWheel.svelte";
  import { nasCare, refreshHealth, loadCare, checkNow as askCheck } from "../../helpers/nascare.svelte.js";
  import { mountDrive, powerDown } from "../../helpers/power.js";

  const STALE = 16 * 60;
  const TEMP_LIMIT = 55;
  const data = $derived(nasCare.data);
  const error = $derived(nasCare.error);
  const refreshing = $derived(nasCare.refreshing);
  let pushState = $state("checking"); // checking, unsupported, off, on, blocked
  let endpoint = null;
  let detail = $state(null); // the tile opened for its details

  const h = $derived(data?.health);
  const age = $derived(h ? Math.max(0, data.now - h.collectedAt) : 0);
  const stale = $derived(!!h && age > STALE);
  // The health check's warnings, less those dismissed as they read now (a warning comes back if it changes, with
  // more errors, say); and, from V-alt itself, whether downloads work: running isn't enough if V-alt can't reach it.
  let dismissed = $state({});
  const alerts = $derived([
    ...(data?.downloads === "broken" ? [{ key: "downloads", level: "critical", title: "Downloads aren't working", detail: "V-alt can't reach its downloader, so nothing new can be downloaded. Restarting the Pi brings it back." }] : []),
    ...(h?.alerts || []),
  ].filter((a) => a.level === "critical" || ({ ...data?.seen, ...dismissed })[a.key] !== a.detail));
  async function dismiss(a) {
    dismissed = { ...dismissed, [a.key]: a.detail };
    try { await post("api/health/seen", { key: a.key, detail: a.detail }); } catch (err) { failed(err); }
  }
  const level = $derived(alerts.some((a) => a.level === "critical") ? "critical" : alerts.length || stale ? "warning" : "good");
  const used = $derived(h?.drive.total ? h.drive.total - h.drive.free : 0);
  const usedPct = $derived(h?.drive.total ? (used / h.drive.total) * 100 : 0);

  // Network drives: drives shared over the home network, connected as folders.
  const net = $derived(nasCare.net);
  let netBusy = $state("");
  const netDrive = $derived(net?.drives?.find((d) => d.id === detail?.slice(4)));
  const loadNet = loadCare;
  // Looking after the NAS: drive self-tests, updates, a restart; started here, run by the NAS.
  const care = $derived(nasCare.care);
  const autoUpd = $derived(nasCare.autoUpdates);
  const sched = $derived(nasCare.schedule);
  const upd = $derived(care?.updates || {});
  const updWaiting = $derived(upd.available?.length || 0);
  // When updates run: daily, weekly or monthly at a time, chosen like the backups'.
  const updWhen = $derived(nasCare.updateSchedule || { every: "weekly", at: 5, min: 0 });
  const whenText = $derived(`${OFTEN.find((o) => o[0] === updWhen.every)?.[1] || "Weekly"} at ${timeLabel(updWhen.at, updWhen.min)}`);
  let pickingUpdTime = $state(false);
  async function setAuto(on) {
    nasCare.autoUpdates = on;
    try { await post("api/care/settings", { autoUpdates: on }); toast(on ? "Updates install by themselves" : "The NAS only checks for updates now"); } catch (err) { nasCare.autoUpdates = !on; failed(err); }
  }
  async function setWhen(change) {
    const before = nasCare.updateSchedule;
    nasCare.updateSchedule = { ...updWhen, ...change };
    try { nasCare.updateSchedule = (await post("api/care/settings", change)).updateSchedule; } catch (err) { nasCare.updateSchedule = before; failed(err); }
  }
  let careBusy = $state("");
  async function careAsk(job, done) {
    careBusy = job;
    try {
      const res = await askNetDrives({ action: "care", job });
      if (!res.ok) toast(res.error); else if (done) toast(done);
      await loadNet();
    } catch (err) { failed(err); }
    careBusy = "";
  }
  const testAgo = (sec) => new Date(sec * 1000).toLocaleDateString(undefined, { day: "numeric", month: "short" });
  // Turning off, or letting go of the drive, safely: the NAS stops what writes to the drive, writes everything out
  // and parks the drive first. While it does, a screen says what's happening, then when it's safe to unplug.
  let powering = $state(null); // { kind: "off" | "eject", stage: "working" | "done" | "failed", error }
  const left = leaving();
  function confirmPower(kind) {
    detail = null;
    askConfirm(kind === "off" ? {
      title: "Turn off the NAS?", action: "Turn off",
      text: "Downloads, backups and anything playing stop, everything is written to the drive and it's parked. Then the Pi turns off. To turn it on again, unplug its power and plug it back in.",
      run: () => startPower("off"),
    } : {
      title: "Eject the drive?", action: "Eject",
      text: "Downloads, backups and anything playing stop, everything is written to the drive and it's parked. The Pi stays on. Plug the drive back in and it's ready again within a few minutes.",
      run: () => startPower("eject"),
    });
  }
  async function startPower(kind) {
    powering = { kind, stage: "working" };
    const end = await powerDown(kind, { ask: askNetDrives, post, get, poll }, { signal: left, still: () => powering?.stage === "working" });
    if (!end) return;
    powering = { kind, ...end };
    if (kind === "eject" && end.stage === "done") {
      await loadNet();
      checkNow();
    }
  }

  // An ejected drive that's still plugged in, back without unplugging it: the NAS mounts it, and V-alt restarts
  // itself with it a few seconds later.
  const isEjected = $derived(care?.power?.state === "ejected" || care?.power?.state === "mounting");
  let mounting = $state(false);
  async function mountAgain() {
    detail = null;
    powering = null;
    mounting = true;
    try {
      const end = await mountDrive({ ask: askNetDrives, get, poll }, { signal: left });
      if (!end) return;
      if (end.error) toast(end.error);
      else if (end.slow) toast("The drive is taking a while. The NAS carries on mounting it.");
      else {
        // Fresh readings until the page shows the drive back, not the reading from while it was out.
        for (let k = 0; k < 8 && h?.drive.state !== "ok"; k++) await checkNow();
        toast("The drive is back. Downloads and everything else carry on.");
      }
    } catch (err) { failed(err); }
    mounting = false;
    await Promise.all([refresh(), loadNet()]);
  }

  function restartNAS() {
    detail = null;
    askConfirm({
      title: "Restart the NAS?", action: "Restart",
      text: "It's back in about two minutes. Anything playing or downloading stops for that long, and downloads carry on after.",
      run: () => careAsk("restart", "Restarting. V-alt is back in about two minutes."),
    });
  }
  const connectNet = () => openLayer("netdrive", { suggest: net?.suggest || "", done: loadNet, backup: !net?.drives?.some((d) => d.backup) });
  // The backup, as it is now: from the NAS's own record, fresher than the health check's.
  const bk = $derived(net?.backup || h?.backup || { state: "not-set-up" });
  const bkDrive = $derived(net?.drives?.find((d) => d.backup));
  const bkOn = $derived(bk.state !== "not-set-up");
  const copying = $derived(bk.state === "running" || bk.state === "waiting");
  async function netAsk(action, d, extra = {}) {
    netBusy = action;
    try {
      const res = await askNetDrives({ action, drive: d.id, ...extra });
      if (!res.ok) toast(res.error);
      else if (action === "remove") { detail = null; toast(`${d.name} disconnected. Its files are still on the drive.`); }
      else if (action === "backup-now") toast("Backup started. It carries on if you close this.");
      else if (action === "use") toast(extra.backup ? `${d.name} is now the backup drive. The first copy has started.` : `${d.name} is back in Files.`);
      else if (action === "erase") toast(`Erasing ${d.name}. It carries on if you close this.`);
      await loadNet();
    } catch (err) { failed(err); }
    netBusy = "";
  }

  // Using a connected drive the other way: as the backup (out of Files), or as a folder in Files.
  function switchNet(d) {
    detail = null;
    const toBackup = !d.backup;
    askConfirm({
      title: toBackup ? `Use ${d.name} for backup?` : `Show ${d.name} in Files?`, action: toBackup ? "Use for backup" : "Show in Files",
      text: toBackup ? "It leaves Files, and the NAS copies everything onto it every night, starting now. What's already on it stays." : "Nightly backups stop, and it shows up in Files as a folder. The backup copies on it stay there.",
      run: () => netAsk("use", d, { backup: toBackup }),
    });
  }

  function disconnectNet(d) {
    detail = null;
    askConfirm({
      title: `Disconnect ${d.name}?`, action: "Disconnect",
      text: d.backup ? "Nightly backups stop. The copies already on it stay there." : "It leaves Files. Everything on it stays on the drive, and you can connect it again any time.",
      run: () => netAsk("remove", d),
    });
  }

  // Erasing a network drive: everything on it, for good, so its name is typed to be sure.
  function eraseNet(d) {
    detail = null;
    askName({
      title: `Erase everything on ${d.name}? Type ${d.name} to confirm`, initial: "", action: "Erase",
      submit: async (v) => {
        if (v.trim() !== d.name) throw new Error(`Type ${d.name} exactly to erase it.`);
        await netAsk("erase", d);
      },
    });
  }

  // V-alt has the drive and the last reading says it hasn't, or the other way round (just ejected or mounted):
  // read again every few seconds until they agree, rather than show the old reading.
  const disagree = $derived(!!data && !!h && (h.drive.state === "ok") !== !!data.storage);
  // One refresh for the whole page: every few seconds while something is changing (the readings disagree, updates
  // are being looked for or installed, a backup copies), otherwise every 30 seconds.
  const pace = $derived(disagree || upd.checking || upd.state === "running" || copying ? 3000 : 30000);
  $effect(() => every(pace, () => { refresh(); loadNet(); }));

  const refresh = refreshHealth;

  async function checkNow() {
    try { await askCheck(post); } catch (err) { failed(err); }
  }

  // In the Android app, the phone's own notifications: the app asks V-alt for anything new, as web push can't reach
  // inside it.
  const appNotices = appCan("notices");
  if (appNotices) fromApp("Notices", (st) => { pushState = st; if (st === "on") toast("Notifications are on"); });

  async function checkPush() {
    if (appNotices) { pushState = app.notices(); return; }
    if (!("serviceWorker" in navigator) || !("PushManager" in window) || !("Notification" in window)) { pushState = "unsupported"; return; }
    if (Notification.permission === "denied") { pushState = "blocked"; return; }
    try {
      const reg = await navigator.serviceWorker.ready;
      const sub = await reg.pushManager.getSubscription();
      endpoint = sub?.endpoint || null;
      pushState = sub ? "on" : "off";
    } catch { pushState = "unsupported"; }
  }

  function keyBytes(b64) {
    const s = atob(b64.replace(/-/g, "+").replace(/_/g, "/"));
    return Uint8Array.from(s, (c) => c.charCodeAt(0));
  }

  async function turnOn() {
    if (appNotices) { app.setNotices(true); return; }
    try {
      const perm = await Notification.requestPermission();
      if (perm !== "granted") { pushState = perm === "denied" ? "blocked" : "off"; return; }
      const reg = await navigator.serviceWorker.ready;
      const { key } = await get("api/push/key");
      const sub = await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: keyBytes(key) });
      const j = sub.toJSON();
      await post("api/push/subscribe", { endpoint: j.endpoint, p256dh: j.keys.p256dh, auth: j.keys.auth });
      endpoint = j.endpoint;
      pushState = "on";
      await post("api/push/test");
      toast("Sending a test alert");
    } catch (err) { failed(err); }
  }

  async function turnOff() {
    if (appNotices) { app.setNotices(false); pushState = "off"; return; }
    try {
      const reg = await navigator.serviceWorker.ready;
      const sub = await reg.pushManager.getSubscription();
      await sub?.unsubscribe();
      if (endpoint) await post("api/push/unsubscribe", { endpoint });
      endpoint = null;
      pushState = "off";
    } catch (err) { failed(err); }
  }

  async function sendTest() {
    try { await post("api/push/test"); toast("Sending a test alert"); } catch (err) { failed(err); }
  }

  refresh();
  onMount(() => {
    checkPush();
    loadNet();
    // Readings more than a minute old are checked again on opening the page, so it shows how the NAS is now.
    refresh().then(() => { if (h && data.now - h.collectedAt > 60 && !refreshing) checkNow(); });
  });

  function duration(sec) {
    const d = Math.floor(sec / 86400), hr = Math.floor((sec % 86400) / 3600), m = Math.floor((sec % 3600) / 60);
    if (d) return `${d} d ${hr} h`;
    if (hr) return `${hr} h ${m} min`;
    return `${m} min`;
  }
  function ago(sec) {
    if (sec < 90) return "just now";
    if (sec < 5400) return `${Math.round(sec / 60)} min ago`;
    return `${Math.round(sec / 3600)} h ago`;
  }
  const count = (v) => (v == null ? "—" : String(v));
  const LVL = { good: "ok", warning: "warning", critical: "critical", info: "info" };
  const expiry = (s) => new Date(s).toLocaleDateString(undefined, { day: "numeric", month: "short", year: "numeric" });
  const neverExpires = (s) => !s || s.startsWith("0001-");
</script>

{#snippet dot(lvl)}<i class="dot lvl-{lvl}"></i>{/snippet}

{#snippet state(lvl, label)}
  <span class="state"><span class="glyph lvl-{lvl}"><Icon name={LVL[lvl]} /></span>{label}</span>
{/snippet}

<header class="top">
  <button class="square" aria-label="Back" onclick={() => (history.length > 1 ? goBack() : navigate("#/home"))}><Icon name="back" /></button>
  <div class="top-title">
    <h1>NAS</h1>
  </div>
  <div class="glass-group">
    <button aria-label="Services" onclick={() => navigate("#/services")}><Icon name="gear" /></button>
    <button class="bell" aria-label="Notifications{ui.unread ? `, ${ui.unread} new` : ""}" onclick={() => navigate("#/notifications")}><Icon name="bell" />{#if ui.unread}<i>{ui.unread > 9 ? "9+" : ui.unread}</i>{/if}</button>
    {#if h}<button aria-label="Check now" disabled={refreshing} onclick={checkNow}><Icon name="refresh" /></button>{/if}
    <button aria-label="Turn off or eject" onclick={() => (detail = "shutdown")}><Icon name="power" /></button>
  </div>
</header>

{#if error}
  <Empty glyph="info" title="Can't reach the NAS" text={error.message}><button class="pill" onclick={refresh}>Try again</button></Empty>
{:else if data && !h}
  <Empty glyph="drive" title="Waiting for the first health check" text="It runs a minute or so after the Pi starts." />
{:else if h}
  {@const driveBad = alerts.some((a) => a.key.startsWith("drive-") && a.level === "critical")}
  {@const running = h.services.filter((x) => x.state === "active").length}
  <!-- One sign per warning: the headline carries one only when there's no warning below to carry it. -->
  <div class="dash-status lvl-{level}">
    {#if level === "good"}<span class="glyph lvl-{level}"><Icon name={LVL[level]} /></span>{/if}
    <div class="dash-status-text">
      <b>{level === "good" ? "All good" : level === "critical" ? "Needs attention now" : "Worth a look"}</b>
      <span>{refreshing ? "Checking now…" : stale ? `Last checked ${ago(age)}` : `Checked ${ago(age)}`}</span>
    </div>
  </div>
  {#if stale}
    <div class="alert"><span class="glyph lvl-warning"><Icon name="warning" /></span><div><b>Health checks have stopped</b><p>These readings are {ago(age)} old, so they may be out of date.</p></div></div>
  {/if}
  {#if isEjected}
    <div class="alert ej-card"><span class="glyph lvl-info"><Icon name="drive" /></span><div><b>{mounting || care.power.state === "mounting" ? "Mounting the drive…" : "Drive ejected"}</b><p>{care.power.error || "It's safe to unplug. Downloads and backups are paused until it's back."}</p>
      <button class="btn-soft" disabled={mounting || care.power.state === "mounting"} onclick={mountAgain}>{mounting || care.power.state === "mounting" ? "Mounting…" : "Mount again"}</button></div></div>
  {/if}
  {#each alerts.filter((a) => !(isEjected && a.key === "drive-ejected")) as a (a.key)}
    <div class="alert"><span class="glyph lvl-{a.level}"><Icon name={LVL[a.level]} /></span><div><b>{a.title}</b><p>{a.detail}</p></div>
      {#if a.level !== "critical"}<button class="alert-dismiss" aria-label="Dismiss {a.title}" onclick={() => dismiss(a)}><Icon name="close" /></button>{/if}</div>
  {/each}

  <div class="dash">
    <button class="dtile tile-wide" onclick={() => navigate("#/insights")}>
      <span class="tile-head"><Icon name="folder" />Storage</span>
      {#if h.drive.total}
        <span class="tile-big">{bytes(h.drive.free)}<small> free</small></span>
        <span class="tile-bar" role="img" aria-label="{usedPct.toFixed(1)}% used"><i style:width="{Math.max(usedPct, 0.8)}%"></i></span>
        <span class="tile-sub">{bytes(used)} used of {bytes(h.drive.total)} · What's using it ›</span>
      {:else}
        <span class="tile-big lvl-critical">{h.drive.state === "missing" ? "Not connected" : "Not available"}</span>
      {/if}
    </button>

    {#if net}
      <section class="dtile tile-wide tile-net">
        <span class="tile-head"><Icon name="drive" />Network drives</span>
        {#each net.drives as d (d.id)}
          <button class="net-row" onclick={() => (detail = "net:" + d.id)}>
            <b>{d.name}</b>
            <span class="tile-sub">{@render dot(d.state === "connected" ? "good" : "warning")}{d.backup ? "Backup · " : ""}{d.state === "connected" ? `${bytes(d.free)} free of ${bytes(d.size)}` : "Can't be reached"}</span>
            <span class="chev"><Icon name="next" /></span>
            {#if d.state === "connected" && d.size}<span class="tile-bar" role="img" aria-label="{(((d.size - d.free) / d.size) * 100).toFixed(1)}% used"><i style:width="{Math.max(((d.size - d.free) / d.size) * 100, 0.8)}%"></i></span>{/if}
          </button>
        {:else}
          <span class="tile-sub">Add room with a drive plugged into your router, or a folder shared by a computer at home.</span>
        {/each}
        <button class="btn-soft" onclick={connectNet}><Icon name="plus" />Connect a drive</button>
      </section>
    {/if}

    <button class="dtile" onclick={() => (detail = "drive")}>
      <span class="tile-head"><Icon name="drive" />Drive</span>
      <span class="tile-big">{h.drive.asleep ? "Asleep" : h.drive.tempC == null ? "—" : `${h.drive.tempC}°C`}</span>
      <span class="tile-sub">{@render dot(h.drive.state !== "ok" || driveBad ? "critical" : "good")}{h.drive.state !== "ok" ? "Not connected" : driveBad ? "Problem" : "Healthy"}</span>
    </button>

    <button class="dtile" onclick={() => (detail = "pi")}>
      <span class="tile-head"><Icon name="chart" />Processor</span>
      <span class="tile-big">{h.cpuTempC == null ? "—" : `${h.cpuTempC.toFixed(0)}°C`}</span>
      <span class="tile-sub">{@render dot((h.cpuTempC || 0) >= 70 ? "warning" : "good")}{h.cpuPct == null ? "—" : `${h.cpuPct.toFixed(0)}% busy`}</span>
    </button>

    <button class="dtile" onclick={() => (detail = "pi")}>
      <span class="tile-head"><Icon name="grid" />Memory</span>
      <span class="tile-big">{Math.round(((h.memTotal - h.memAvail) / h.memTotal) * 100)}<small>%</small></span>
      <span class="tile-bar"><i style:width="{((h.memTotal - h.memAvail) / h.memTotal) * 100}%"></i></span>
      <span class="tile-sub">{bytes(h.memTotal - h.memAvail)} of {bytes(h.memTotal)}</span>
    </button>

    <button class="dtile" onclick={() => (detail = "power")}>
      <span class="tile-head"><Icon name="bolt" />Power</span>
      <span class="tile-big">{h.power.lowNow ? "Low" : "Normal"}</span>
      <span class="tile-sub">{@render dot(h.power.lowNow ? "warning" : "good")}{h.power.dips} {h.power.dips === 1 ? "dip" : "dips"} since start</span>
    </button>

    <button class="dtile" onclick={() => (detail = "services")}>
      <span class="tile-head"><Icon name="list" />Services</span>
      <span class="tile-big">{running}<small>/{h.services.length}</small></span>
      <span class="tile-sub">{@render dot(running === h.services.length ? "good" : "critical")}{running === h.services.length ? "All running" : `${h.services.length - running} stopped`}</span>
    </button>

    <button class="dtile" onclick={() => (detail = "remote")}>
      <span class="tile-head"><Icon name="link" />Remote access</span>
      <span class="tile-big">{h.tailOnline ? "Online" : "Offline"}</span>
      <span class="tile-sub">{@render dot(h.tailOnline ? "good" : "warning")}{neverExpires(h.keyExpiry) ? "Never expires" : `Until ${expiry(h.keyExpiry)}`}</span>
    </button>

    <!-- Backup: the tile opens what's backed up; its corner button backs up now. -->
    <div class="dtile tile-backup">
      <button class="tile-hit" aria-label="Backup: what's backed up" onclick={() => (bkOn ? navigate("#/backup") : (detail = "backup"))}></button>
      <span class="tile-head"><Icon name="copy" />Backup</span>
      {#if bkOn}<button class="tile-corner" class:spinning={copying || netBusy === "backup-now"} aria-label="Back up now" title="Back up now" disabled={copying || !!netBusy || !bkDrive} onclick={() => netAsk("backup-now", bkDrive)}><Icon name="refresh" /></button>{/if}
      <span class="tile-big tile-mid">{!bkOn ? "Off" : copying ? `${Math.round((bk.done || 0) * 100)}%` : bk.state === "failed" ? "Failed" : "Up to date"}</span>
      {#if copying}<span class="tile-bar"><i style:width="{Math.max((bk.done || 0) * 100, 2)}%"></i></span>{/if}
      <span class="tile-sub">{@render dot(!bkOn || bk.state === "failed" ? "warning" : "good")}{!bkOn ? "Not set up yet" : copying ? "Copying now" : bk.state === "failed" ? "Tap for details" : `Last copy ${ago(Math.max(0, Date.now() / 1000 - bk.last))}`}</span>
    </div>

    <button class="dtile" onclick={() => (detail = "updates")}>
      <span class="tile-head"><Icon name="download" />Updates</span>
      <span class="tile-big tile-mid">{upd.state === "running" ? "Installing" : upd.reboot ? "Restart" : updWaiting ? `${updWaiting} waiting` : "Up to date"}</span>
      <span class="tile-sub">{@render dot(upd.state === "failed" || upd.reboot || updWaiting ? "warning" : "good")}{upd.state === "failed" ? "Didn't install" : upd.reboot ? "To finish updates" : upd.checked ? `Checked ${ago(Math.max(0, Date.now() / 1000 - upd.checked))}` : autoUpd ? whenText : "Not checked yet"}</span>
    </button>

    <section class="dtile tile-wide tile-chart">
      <span class="tile-head"><Icon name="chart" />Drive temperature<span class="tile-head-end">{TEMP_LIMIT}°C limit</span></span>
      <TempChart samples={h.history || []} limit={TEMP_LIMIT} />
    </section>

    <section class="dtile tile-wide tile-row">
      <span class="tile-head"><Icon name="bell" />Phone alerts</span>
      {#if pushState === "off"}<button class="pill primary" onclick={turnOn}>Turn on</button>
      {:else if pushState === "on"}<span class="tile-actions">{#if !appNotices}<button class="pill" onclick={sendTest}>Test</button>{/if}<button class="pill" onclick={turnOff}>Turn off</button></span>
      {:else if pushState === "blocked"}<span class="tile-sub">{appNotices ? "Blocked in the phone's settings for V-alt" : "Blocked in this browser's settings"}</span>
      {:else if pushState === "unsupported"}<span class="tile-sub">Not available in this browser</span>{/if}
    </section>
  </div>

  {#if detail}
    <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
    <div class="scrim dash-scrim" onclick={(ev) => { if (ev.target === ev.currentTarget) detail = null; }}>
      <div class="dash-sheet" role="dialog" aria-modal="true" aria-label="Details">
        {#if netDrive}
          {@const nd = netDrive}
          {@const ok = nd.state === "connected"}
          <div class="nd-head">
            <span class="nd-icon" class:off={!ok}><Icon name={nd.backup ? "copy" : "drive"} /></span>
            <div class="nd-title">
              <b>{nd.name}</b>
              <span>{@render dot(nd.erasing ? "warning" : ok ? "good" : "warning")}{nd.erasing ? "Erasing" : ok ? "Connected" : "Can't be reached"} · {nd.backup ? "Nightly backup" : "In Files"}</span>
            </div>
            <button class="round" aria-label="Close" onclick={() => (detail = null)}><Icon name="close" /></button>
          </div>
          {#if ok && nd.size}
            <div class="nd-cap">
              <span class="nd-free">{bytes(nd.free)}<small> free</small></span>
              <span class="tile-bar"><i style:width="{Math.max(((nd.size - nd.free) / nd.size) * 100, 0.8)}%"></i></span>
              <span class="sub">{bytes(nd.size - nd.free)} used of {bytes(nd.size)}</span>
            </div>
          {/if}
          {#if !ok || nd.erasing}<p class="nd-note">{nd.error}</p>
          {:else if nd.readMB && nd.readMB < 3}<p class="nd-note">This drive is slow. It's fine for watching, but copying large files to it takes a while.</p>{/if}
          <div class="nd-group">
            <dl class="nd-rows">
              {#if ok}<dt>Speed</dt><dd>{netBusy === "speed" ? "Measuring…" : nd.readMB ? `${nd.readMB} MB/s read · ${nd.writeMB} MB/s write` : "Not measured"}</dd>{/if}
              <dt>Address</dt><dd>\\{nd.host}\{nd.share}{nd.version ? ` · SMB ${nd.version}` : ""}</dd>
            </dl>
          </div>
          <div class="nd-group">
            {#if !nd.backup}<button class="sheet-btn" disabled={!ok} onclick={() => { detail = null; navigate(folderHash(nd.name)); }}><Icon name="folder" /><span class="grow-name">Open in Files</span><span class="chev"><Icon name="next" /></span></button>{/if}
            {#if nd.backup}<button class="sheet-btn" disabled={!!netBusy || !ok || bk.state === "running"} onclick={() => netAsk("backup-now", nd)}><Icon name="refresh" /><span class="grow-name">{bk.state === "running" ? `Copying now · ${Math.round((bk.done || 0) * 100)}%` : netBusy === "backup-now" ? "Starting…" : "Back up now"}</span></button>{/if}
            <button class="sheet-btn" disabled={!!netBusy || !ok || nd.erasing} onclick={() => switchNet(nd)}><Icon name={nd.backup ? "folder" : "copy"} /><span class="grow-name">{netBusy === "use" ? "Switching…" : nd.backup ? "Show in Files instead" : "Use for nightly backup"}</span></button>
            <button class="sheet-btn" disabled={!!netBusy || !ok} onclick={() => netAsk("speed", nd)}><Icon name="chart" /><span class="grow-name">{netBusy === "speed" ? "Measuring speed…" : "Measure speed"}</span>{#if netBusy === "speed"}<span class="subs-spin"></span>{/if}</button>
            <button class="sheet-btn" disabled={!!netBusy} onclick={() => disconnectNet(nd)}><Icon name="external" /><span class="grow-name">Disconnect</span></button>
          </div>
          <div class="nd-group">
            <button class="sheet-btn danger" disabled={!!netBusy || nd.erasing || !ok} onclick={() => eraseNet(nd)}><Icon name="trash" /><span class="grow-name">{nd.erasing ? "Erasing…" : "Erase everything on it…"}</span></button>
          </div>
        {:else}
        <div class="dash-sheet-head"><b>{netDrive ? netDrive.name : { drive: "Drive", pi: "Raspberry Pi", power: "Power", services: "Services", remote: "Remote access", backup: "Backup", updates: "Updates", shutdown: "Turn off safely" }[detail]}</b><button class="round" aria-label="Close" onclick={() => (detail = null)}><Icon name="close" /></button></div>
        {#if detail === "drive"}
          <dl class="stats">
            {#if h.drive.model}<dt>Model</dt><dd>{h.drive.model}</dd>{/if}
            <dt>Temperature</dt><dd>{h.drive.asleep ? "Asleep, cooling" : h.drive.tempC == null ? "—" : `${h.drive.tempC}°C`}</dd>
            <dt>Bad sectors</dt><dd>{count(h.drive.reallocated == null && h.drive.pending == null ? null : (h.drive.reallocated || 0) + (h.drive.pending || 0) + (h.drive.uncorrectable || 0))}</dd>
            <dt>Cable errors</dt><dd>{count(h.drive.cableErrors)}</dd>
            <dt>Read or write errors</dt><dd>{h.drive.ioErrors}</dd>
            <dt>Hours powered on</dt><dd>{count(h.drive.hours)}</dd>
          </dl>
          <p class="nf-label nd-label">Self-tests</p>
          <div class="nd-group">
            {#if care?.drive?.running}
              <div class="sheet-btn vs-static"><span class="subs-spin"></span><span class="bp-name"><span>{care.drive.running === "long" ? "Full test running" : "Quick test running"}</span><small>{care.drive.running === "long" ? "Reads every part of the drive, about two hours. The drive stays awake until it's done." : "About two minutes."}</small></span></div>
            {/if}
            {#each (care?.drive?.tests || []).slice(0, 3) as t (t.at + t.kind)}
              <div class="sheet-btn vs-static"><Icon name={t.passed ? "check" : "warning"} /><span class="bp-name"><span>{t.kind === "Extended" ? "Full test" : "Quick test"} · {t.passed ? "passed" : "found a problem"}</span><small>{testAgo(t.at)}{t.passed ? "" : ` · ${t.status}`}</small></span></div>
            {:else}
              {#if !care?.drive?.running}<div class="sheet-btn vs-static"><Icon name="info" /><span class="bp-name"><span>No tests yet</span><small>Quick test weekly, full test monthly</small></span></div>{/if}
            {/each}
            <button class="sheet-btn" disabled={!!careBusy || !!care?.drive?.running} onclick={() => careAsk("drive-short", "Quick test started. It takes about two minutes.")}><Icon name="refresh" /><span class="grow-name">Quick test</span><span class="nd-hint">2 min</span></button>
            <button class="sheet-btn" disabled={!!careBusy || !!care?.drive?.running} onclick={() => careAsk("drive-long", "Full test started. It takes about two hours, and the NAS works as normal meanwhile.")}><Icon name="drive" /><span class="grow-name">Run a full test</span><span class="nd-hint">2 h</span></button>
          </div>
          <p class="nd-foot">The drive checks itself: a quick test every Wednesday and a full one on the 1st, early in the morning.</p>
        {:else if detail === "pi"}
          <dl class="stats">
            <dt>Processor temperature</dt><dd>{h.cpuTempC == null ? "—" : `${h.cpuTempC.toFixed(0)}°C`}</dd>
            <dt>Processor busy</dt><dd>{h.cpuPct == null ? "—" : `${h.cpuPct.toFixed(0)}%`}</dd>
            <dt>Waiting on the drive</dt><dd>{h.ioWaitPct == null ? "—" : `${h.ioWaitPct.toFixed(0)}%`}</dd>
            <dt>Memory in use</dt><dd>{bytes(h.memTotal - h.memAvail)} of {bytes(h.memTotal)}</dd>
            <dt>SD card free</dt><dd>{bytes(h.sdFree)} of {bytes(h.sdTotal)}</dd>
            <dt>Up for</dt><dd>{duration(h.uptimeSec)}</dd>
          </dl>
        {:else if detail === "shutdown"}
          <p class="nd-foot">Before unplugging the drive or the Pi, let the NAS finish what it's writing and park the drive, so nothing is damaged.</p>
          <div class="nd-group">
            <button class="sheet-btn" onclick={() => confirmPower("off")}><Icon name="power" /><span class="bp-name"><span>Turn off</span><small>Safe to unplug the drive and the power after</small></span></button>
            {#if isEjected}
              <button class="sheet-btn" disabled={mounting} onclick={mountAgain}><Icon name="drive" /><span class="bp-name"><span>{mounting ? "Mounting…" : "Mount the drive again"}</span><small>If it's still plugged in, no need to unplug it</small></span></button>
            {:else}
              <button class="sheet-btn" onclick={() => confirmPower("eject")}><Icon name="drive" /><span class="bp-name"><span>Eject the drive</span><small>The Pi stays on; plug the drive back in any time</small></span></button>
            {/if}
            <button class="sheet-btn" onclick={restartNAS}><Icon name="refresh" /><span class="bp-name"><span>Restart</span><small>Back in about two minutes</small></span></button>
          </div>
        {:else if detail === "updates"}
          <div class="nd-group">
            <div class="sheet-btn vs-static"><Icon name={upd.state === "failed" ? "warning" : upd.reboot || updWaiting ? "info" : "check"} /><span class="bp-name"><span>{upd.checking ? "Checking for updates…" : upd.state === "running" ? "Installing updates…" : upd.state === "failed" ? "Updates didn't install" : upd.reboot ? "Restart to finish updates" : updWaiting ? `${updWaiting} ${updWaiting === 1 ? "update" : "updates"} waiting` : "Up to date"}</span><small>{upd.state === "failed" ? upd.error : upd.error ? upd.error : [upd.checked ? `Checked ${ago(Math.max(0, Date.now() / 1000 - upd.checked))}` : "", upd.last ? `last installed ${testAgo(upd.last)}${upd.installed ? ` (${upd.installed})` : ""}` : ""].filter(Boolean).join(" · ") || "V-alt and the Pi's system"}{upd.valt && upd.valt !== "dev" ? ` · V-alt ${upd.valt}` : ""}</small></span></div>
            {#if updWaiting && !upd.reboot}<div class="sheet-btn vs-static"><Icon name="list" /><span class="bp-name"><span>What's waiting</span><small>{upd.available.join(", ")}</small></span></div>{/if}
            <button class="sheet-btn" disabled={!!careBusy || upd.checking || upd.state === "running"} onclick={() => careAsk("updates-check")}><Icon name="search" /><span class="grow-name">{upd.checking || careBusy === "updates-check" ? "Checking…" : "Check for updates"}</span></button>
            {#if updWaiting}<button class="sheet-btn" disabled={!!careBusy || upd.checking || upd.state === "running"} onclick={() => careAsk("updates", "Installing updates. It takes a few minutes, and the NAS keeps working.")}><Icon name="download" /><span class="grow-name">{upd.state === "running" || careBusy === "updates" ? "Installing…" : `Install ${updWaiting} ${updWaiting === 1 ? "update" : "updates"}`}</span></button>{/if}
            {#if upd.reboot}<button class="sheet-btn" disabled={!!careBusy} onclick={restartNAS}><Icon name="refresh" /><span class="grow-name">Restart the NAS</span></button>{/if}
          </div>
          <div class="nd-group">
            <label class="sheet-btn nd-switch-row"><Icon name="refresh" /><span class="bp-name"><span>Install automatically</span><small>{autoUpd ? "V-alt restarts by itself; the Pi never does" : "The NAS only checks; you install"}</small></span><input type="checkbox" role="switch" class="switch" checked={autoUpd} onchange={(ev) => setAuto(ev.currentTarget.checked)} /></label>
          </div>
          <div class="nd-group bp-list sch">
            <div class="sch-row">
              <Icon name="clock" />
              <div class="sch-body">
                <span class="sch-name">Schedule</span>
                <small>Next {nextLabel(updWhen.next)}</small>
                <div class="sch-controls">
                  <div class="seg small" role="radiogroup" aria-label="How often: Updates">
                    {#each OFTEN as [k, name] (k)}<button role="radio" aria-checked={updWhen.every === k} onclick={() => setWhen({ every: k })}>{name}</button>{/each}
                  </div>
                  <button class="sch-time" aria-label="Time: Updates" onclick={() => (pickingUpdTime = true)}>{timeLabel(updWhen.at, updWhen.min)}</button>
                </div>
              </div>
            </div>
          </div>
          {#if pickingUpdTime}
            <TimeWheel title="Updates" hour={updWhen.at} minute={updWhen.min} cancel={() => (pickingUpdTime = false)}
              done={(h, m) => { pickingUpdTime = false; setWhen({ at: h, min: m }); }} />
          {/if}
        {:else if detail === "power"}
          <dl class="stats">
            <dt>Right now</dt><dd>{h.power.lowNow ? "Low" : "Normal"}</dd>
            <dt>Short dips since the Pi started</dt><dd>{h.power.dips}</dd>
            <dt>Slowed down to save power</dt><dd>{h.power.slowedNow ? "Yes" : "No"}</dd>
          </dl>
          {#if h.power.dips > 0 && !h.power.lowNow}<p class="sub">A short dip when the drive spins up is expected until it's on a powered hub.</p>{/if}
        {:else if detail === "services"}
          {#each h.services as x (x.name)}
            <div class="service"><span>{x.label}</span>{#if x.state === "active"}{@render state("good", "Running")}{:else}{@render state("critical", "Stopped")}{/if}</div>
          {/each}
        {:else if detail === "remote"}
          <dl class="stats"><dt>Tailscale</dt><dd>{h.tailOnline ? "Online" : "Offline"}</dd><dt>Access expires</dt><dd>{neverExpires(h.keyExpiry) ? "Never" : expiry(h.keyExpiry)}</dd></dl>
          {#if !neverExpires(h.keyExpiry)}<p class="sub">Turn off key expiry for this device on Tailscale's Machines page so it can't lock you out.</p>{/if}
        {:else if detail === "backup"}
          {#if !bkOn}
            <p class="sub">Everything on the NAS is the only copy until a backup drive is connected. Plug a drive into your router and connect it here: the NAS copies everything onto it every night.</p>
            <div class="nd-group nd-gap"><button class="sheet-btn" onclick={() => { detail = null; connectNet(); }}><Icon name="plus" /><span class="grow-name">Add backup drive</span><span class="chev"><Icon name="next" /></span></button></div>
          {:else}
            <div class="nd-group"><dl class="nd-rows">
              <dt>Drive</dt><dd>{bk.drive || bkDrive?.name || "—"}</dd>
              <dt>Status</dt><dd>{bk.state === "running" ? `Copying, ${Math.round((bk.done || 0) * 100)}%` : bk.state === "waiting" ? "First copy starting" : bk.state === "failed" ? "Didn't finish" : "Up to date"}</dd>
              <dt>Last complete copy</dt><dd>{bk.last ? ago(Math.max(0, Date.now() / 1000 - bk.last)) : "Not yet"}</dd>
              {#if bk.took}<dt>Took</dt><dd>{duration(bk.took)}</dd>{/if}
              {#if bk.last && bk.state === "ok"}<dt>Copied last time</dt><dd>{bytes(bk.copied || 0)}</dd>{/if}
              {#if bk.size}<dt>Backup drive</dt><dd>{bytes(bk.free)} free of {bytes(bk.size)}</dd>{/if}
              {#if sched}<dt>Next copy</dt><dd>{nextLabel(sched.next.files)}</dd>{/if}
            </dl></div>
            {#if bk.state === "failed"}<p class="nd-note">{bk.error}</p>{/if}
            {#if bk.skipped}<p class="nd-note">{bk.skipped} {bk.skipped === 1 ? "file" : "files"} couldn't be copied, usually because the drive can't hold their names.</p>{/if}
            <p class="nd-foot">Files changed or deleted on the NAS are kept on the backup drive for a month, in "Replaced or deleted".</p>
            <div class="nd-group">
              <button class="sheet-btn" disabled={!!netBusy || bk.state === "running" || !bkDrive} onclick={() => netAsk("backup-now", bkDrive)}><Icon name="refresh" /><span class="grow-name">{bk.state === "running" ? "Copying now…" : netBusy === "backup-now" ? "Starting…" : "Back up now"}</span></button>
              <button class="sheet-btn" onclick={() => { detail = null; navigate("#/backup"); }}><Icon name="list" /><span class="grow-name">What's backed up</span><span class="chev"><Icon name="next" /></span></button>
              {#if bkDrive}<button class="sheet-btn" onclick={() => (detail = "net:" + bkDrive.id)}><Icon name="drive" /><span class="grow-name">{bkDrive.name}</span><span class="chev"><Icon name="next" /></span></button>{/if}
            </div>
          {/if}
        {/if}
        {/if}
      </div>
    </div>
  {/if}

  {#if powering}
    <div class="scrim dash-scrim pw-scrim">
      <div class="dash-sheet pw" role="alertdialog" aria-modal="true" aria-label={powering.kind === "off" ? "Turning off" : "Ejecting the drive"}>
        {#if powering.stage === "working"}
          <span class="nf-ring"></span>
          <h3>{powering.kind === "off" ? "Turning off…" : "Ejecting the drive…"}</h3>
          <p>Stopping downloads and backups, writing everything to the drive, and parking it. Don't unplug anything yet.</p>
        {:else if powering.stage === "done"}
          <span class="nf-done"><Icon name="check" /></span>
          <h3>{powering.kind === "off" ? "The NAS is off" : "Safe to unplug the drive"}</h3>
          <p>{powering.kind === "off" ? "You can unplug the drive and the Pi's power now. To turn it on again, plug the power back in." : "Unplug it whenever you like. Plug it back in and it's ready again within a few minutes; V-alt picks it up by itself."}</p>
          {#if powering.kind === "eject"}<button class="nf-primary" onclick={() => { powering = null; refresh(); loadNet(); }}>Done</button><button class="pw-alt" onclick={mountAgain}>Mount it again</button>{/if}
        {:else}
          <span class="nf-done pw-fail"><Icon name="warning" /></span>
          <h3>{powering.kind === "off" ? "It didn't turn off" : "The drive wasn't ejected"}</h3>
          <p>{powering.error}</p>
          <button class="nf-primary" onclick={() => { powering = null; refresh(); }}>OK</button>
        {/if}
      </div>
    </div>
  {/if}

  <ThisPhone />
  <Credits full />

{:else}
  <div class="loading"><div class="spinner" role="status" aria-label="Loading"></div></div>
{/if}
