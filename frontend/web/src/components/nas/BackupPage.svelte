<script>
  // What the backup covers: the files still waiting for a copy, each folder and person on the backup, and what's
  // left out and why. Folders open in Files; Back up now copies what's waiting.
  import Icon from "../common/Icon.svelte";
  import { bytes, changed, every, failed, get, leaving, post, toast } from "../../helpers/state.svelte.js";
  import { restore } from "../../helpers/state.svelte.js";
  import { folderHash, goBack, navigate } from "../../helpers/state.svelte.js";
  import { askNetDrives } from "../../helpers/state.svelte.js";
  import { OFTEN, nextLabel, timeLabel } from "../../helpers/logic.js";
  import TimeWheel from "../common/TimeWheel.svelte";
  import { nasCare, loadCare } from "../../helpers/state.svelte.js";
  let picking = $state(null); // the backup whose time is being picked: [key, label]

  let data = $state(null);
  const drive = $derived(nasCare.net?.drives?.find((x) => x.backup) || null);
  let starting = $state(false);
  let showAll = $state(false);
  const care = $derived(nasCare.care);
  const sched = $derived(nasCare.schedule); // how often and when each backup runs, and when next
  async function setSched(change) {
    const before = sched;
    nasCare.schedule = { ...sched, ...change };
    try {
      nasCare.schedule = await post("api/backup/schedule", { ...change, zone: Intl.DateTimeFormat().resolvedOptions().timeZone });
    } catch (err) { nasCare.schedule = before; failed(err); }
  }
  let deleted = $state([]);
  let asking = $state(""); // a job being asked for
  let bringing = $state(""); // a deleted item coming back
  async function refresh() {
    try {
      const [d] = await Promise.all([get("api/backup/status"), loadCare()]);
      data = d;
    } catch (err) { failed(err); }
  }
  const loadDeleted = () => get("api/backup/deleted").then((d) => (deleted = d.items || [])).catch(() => {});
  loadDeleted();

  // Looking after the backup: a check of every file, or a copy of the Pi's own system, started now.
  async function ask(job) {
    asking = job;
    try {
      const res = await askNetDrives({ action: "care", job });
      if (!res.ok) toast(res.error); else toast(job === "verify" ? "Checking the backup. It runs after any copy under way." : "Copying the system. It takes a few minutes.");
      await refresh();
    } catch (err) { failed(err); }
    asking = "";
  }

  // A deleted file or folder, back where it was.
  async function bringBack(it) {
    bringing = it.path;
    try {
      await restore({ path: it.path, version: it.version }, { signal: left });
      toast(`${it.name} is back`);
      changed();
      await Promise.all([loadDeleted(), refresh()]);
    } catch (err) { if (err?.name !== "AbortError") failed(err); }
    bringing = "";
  }
  refresh();
  const bk = $derived(data?.backup || { state: "not-set-up" });
  const copying = $derived(bk.state === "running" || bk.state === "waiting");
  const busyNow = $derived(copying || care?.sd?.state === "running");
  $effect(() => every(busyNow ? 4000 : 30000, refresh));
  const left = leaving();
  const onIt = $derived(data?.areas.filter((a) => a.in) || []);
  const leftOut = $derived(data?.areas.filter((a) => !a.in) || []);
  const waiting = $derived(showAll ? data?.waiting || [] : (data?.waiting || []).slice(0, 8));

  function ago(sec) {
    const s = Math.max(0, Date.now() / 1000 - sec);
    if (s < 90) return "just now";
    if (s < 3600) return `${Math.round(s / 60)} min ago`;
    if (s < 86400) return `${Math.round(s / 3600)} h ago`;
    return `${Math.round(s / 86400)} days ago`;
  }
  const ICON = { folder: "folder", person: "users", media: "video", drive: "drive", files: "file" };
  const open = (a) => navigate(folderHash(a.path === "." ? "" : a.path));
  const openFile = (w) => navigate(folderHash(w.path.includes("/") ? w.path.slice(0, w.path.lastIndexOf("/")) : ""));

  async function backUpNow() {
    if (!drive) return;
    starting = true;
    try {
      const res = await askNetDrives({ action: "backup-now", drive: drive.id });
      if (!res.ok) toast(res.error); else toast("Backup started.");
      await refresh();
    } catch (err) { failed(err); }
    starting = false;
  }
</script>

<header class="top">
  <button class="square" aria-label="Back" onclick={goBack}><Icon name="back" /></button>
  <div class="top-title"><h1>Backup</h1><span class="readout">{#if drive}On {drive.name}{:else if data}No backup drive{/if}</span></div>
</header>

{#if data}
  <section class="bp-hero">
    <span class="nd-icon bp-icon" class:off={bk.state === "not-set-up" || bk.state === "failed"}><Icon name={copying ? "refresh" : bk.state === "ok" && !data.waitingCount ? "check" : "copy"} /></span>
    <div class="bp-hero-text">
      <b>{bk.state === "not-set-up" ? "Not set up" : copying && bk.checking ? `Checking · ${Math.round((bk.done || 0) * 100)}%` : copying ? `Copying · ${Math.round((bk.done || 0) * 100)}%` : bk.state === "failed" ? "The last copy didn't finish" : data.waitingCount ? `${data.waitingCount} ${data.waitingCount === 1 ? "file" : "files"} waiting` : "Everything is backed up"}</b>
      <span>{bk.state === "not-set-up" ? "Connect a drive and choose Backup on the NAS page." : copying ? "Copying what's changed since the last copy." : bk.state === "failed" ? bk.error : bk.last ? `Last copy ${ago(bk.last)}${sched ? ` · next ${nextLabel(sched.next.files)}` : ""}` : ""}</span>
    </div>
  </section>
  {#if copying}<div class="hairmeter in-card"><i style:width="{Math.max((bk.done || 0) * 100, 1)}%"></i></div>{/if}
  {#if drive}
    <button class="nf-primary bp-now" disabled={copying || starting} onclick={backUpNow}>{#if copying}<span class="subs-spin"></span>Copying…{:else if starting}<span class="subs-spin"></span>Starting…{:else}Back up now{/if}</button>
  {/if}

  {#if data.waitingCount}
    <div class="section-head page-head"><span>{copying ? "Being copied now" : "Waiting for the next copy"}</span><i></i><small>{data.waitingCount} · {bytes(data.waitingBytes)}</small></div>
    <p class="bp-explain">{data.since ? "Added or changed since the last copy." : "Nothing has been copied yet."} {copying ? "" : "They're copied tonight, or now with Back up now."}</p>
    <div class="nd-group bp-list">
      {#each waiting as w (w.path)}
        <button class="sheet-btn" onclick={() => openFile(w)}><Icon name="file" /><span class="bp-name"><span>{w.name}</span><small>{w.path.includes("/") ? w.path.slice(0, w.path.lastIndexOf("/")) : "Top of the NAS"} · {bytes(w.size)}</small></span><span class="bp-dot wait"></span></button>
      {/each}
      {#if !showAll && data.waiting.length > 8}<button class="sheet-btn bp-more" onclick={() => (showAll = true)}><span class="grow-name">Show all {data.waiting.length}{data.waitingCount > data.waiting.length ? ` of ${data.waitingCount}` : ""}</span></button>{/if}
    </div>
  {/if}

  {#if deleted.length}
    <div class="section-head page-head"><span>Deleted from the NAS</span><i></i></div>
    <p class="bp-explain">Still on the backup for a month after they went. Bring one back to where it was.</p>
    <div class="nd-group bp-list">
      {#each deleted.slice(0, 20) as it (it.path)}
        <button class="sheet-btn" disabled={!!bringing} onclick={() => bringBack(it)}><Icon name={it.dir ? "folder" : "file"} /><span class="bp-name"><span>{it.name}</span><small>{it.path.includes("/") ? it.path.slice(0, it.path.lastIndexOf("/")) : "Top of the NAS"}{it.dir ? "" : ` · ${bytes(it.size)}`} · gone since {new Date(it.at * 1000).toLocaleDateString(undefined, { day: "numeric", month: "short" })}</small></span>{#if bringing === it.path}<span class="subs-spin"></span>{:else}<span class="bp-row-action">Restore</span>{/if}</button>
      {/each}
    </div>
  {/if}

  {#if onIt.length}
    <div class="section-head page-head"><span>On the backup</span><i></i></div>
    <div class="nd-group bp-list">
      {#each onIt as a (a.path)}
        <button class="sheet-btn" onclick={() => open(a)}><Icon name={ICON[a.kind]} /><span class="bp-name"><span>{a.name}</span><small>{bytes(a.size)}{a.waiting ? ` · ${a.waiting} waiting` : ""}</small></span><span class="bp-dot" class:wait={a.waiting && bk.state !== "not-set-up"} class:none={bk.state === "not-set-up" || !bk.last}></span></button>
      {/each}
    </div>
  {/if}

  {#if drive}
    <div class="section-head page-head"><span>Checks</span><i></i></div>
    <div class="nd-group bp-list">
      <button class="sheet-btn" disabled={!!asking || bk.checking || copying} onclick={() => ask("verify")}>
        <Icon name="check" />
        <span class="bp-name"><span>Backup check</span><small>{bk.checking ? `Comparing every file · ${Math.round((bk.done || 0) * 100)}%` : bk.checkError ? bk.checkError : bk.verified ? `Every file matched ${ago(bk.verified)}${bk.repaired ? ` · ${bk.repaired} copied again` : ""}` : "Every file compared with the NAS"}</small></span>
        {#if bk.checking || asking === "verify"}<span class="subs-spin"></span>{:else}<span class="bp-row-action">Check now</span>{/if}
      </button>
      <button class="sheet-btn" disabled={!!asking || care?.sd?.state === "running"} onclick={() => ask("sd-backup")}>
        <Icon name="drive" />
        <span class="bp-name"><span>The Pi's system</span><small>{care?.sd?.state === "running" ? "Copying the SD card…" : care?.sd?.state === "failed" ? care.sd.error : care?.sd?.last ? `SD card copied ${ago(care.sd.last)} · ${bytes(care.sd.size)}` : "The SD card, so a dead card is a quick restore"}</small></span>
        {#if care?.sd?.state === "running" || asking === "sd-backup"}<span class="subs-spin"></span>{:else}<span class="bp-row-action">Copy now</span>{/if}
      </button>
    </div>
  {/if}

  {#if drive && sched}
    <div class="section-head page-head"><span>Schedule</span><i></i></div>
    <div class="nd-group bp-list sch">
      {#each [["files", "filesAt", "Your files", "copy"], ["system", "systemAt", "The Pi's system", "drive"], ["check", "checkAt", "Backup check", "check"]] as [key, at, label, icon] (key)}
        <div class="sch-row">
          <Icon name={icon} />
          <div class="sch-body">
            <span class="sch-name">{label}</span>
            <small>Next {nextLabel(sched.next[key])}</small>
            <div class="sch-controls">
              <div class="seg small" role="radiogroup" aria-label="How often: {label}">
                {#each OFTEN as [k, name] (k)}<button role="radio" aria-checked={sched[key] === k} onclick={() => setSched({ [key]: k })}>{name}</button>{/each}
              </div>
              <button class="sch-time" aria-label="Time: {label}" onclick={() => (picking = [key, label])}>{timeLabel(sched[at], sched[key + "Min"])}</button>
            </div>
          </div>
        </div>
      {/each}
    </div>
    <p class="bp-explain">If the NAS is off at a backup's time, it runs as soon as it's back.</p>
  {/if}
  {#if picking}
    <TimeWheel title={picking[1]} hour={sched[picking[0] + "At"]} minute={sched[picking[0] + "Min"]} cancel={() => (picking = null)}
      done={(h, m) => { const key = picking[0]; picking = null; setSched({ [key + "At"]: h, [key + "Min"]: m }); }} />
  {/if}

  {#if leftOut.length}
    <div class="section-head page-head"><span>Left out</span><i></i></div>
    <div class="nd-group bp-list">
      {#each leftOut as a (a.path)}
        <button class="sheet-btn bp-out" onclick={() => open(a)}><Icon name={ICON[a.kind]} /><span class="bp-name"><span>{a.name}</span><small>{a.why}{a.size ? ` · ${bytes(a.size)}` : ""}</small></span></button>
      {/each}
    </div>
    <p class="bp-explain">Who's backed up is set per person in People.</p>
  {/if}
{:else}
  <div class="loading"><div class="spinner" role="status" aria-label="Loading"></div></div>
{/if}
