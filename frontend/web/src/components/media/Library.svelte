<script>
  // Media, in two tabs. Discover: something new to watch, from the film database. Library: what's on the NAS and
  // what's still on its way, every title as a poster. Both can show films, series or all. Search finds downloads.
  // The TV's Library page shows the same titles.
  import { canDownload, offline, openDownloads } from "../../helpers/state.svelte.js";
  import SettingsButton from "../common/SettingsButton.svelte";
  import { convOf, watchConversions } from "../../helpers/media.svelte.js";
  import Skeleton from "../common/Skeleton.svelte";
  import { untrack } from "svelte";
  import Icon from "../common/Icon.svelte";
  import AppOffer from "./AppOffer.svelte";
  import { APK, app, appCan, inApp, onAndroid } from "../../helpers/state.svelte.js";
  import Empty from "../common/Empty.svelte";
  import Discover from "./Discover.svelte";
  import { genres, view } from "../../helpers/media.svelte.js";
  import { navigate, openLayer, route } from "../../helpers/state.svelte.js";
  import { detailsFor, groupLibrary, knownPlaysHere, playsHere } from "../../helpers/media.svelte.js";
  import { bytes, every, failed, get, post, toast, ui } from "../../helpers/state.svelte.js";
  import { askConfirm, askName } from "../../helpers/state.svelte.js";
  import { describe, norm } from "../../helpers/logic.js";

  // #/library/discover (where Media opens) or #/library/mine; older links to movies or tv open the Library on those.
  const tab = $derived(route.path === "discover" || route.path === "" ? "discover" : "mine");
  // All, Films, Series or Anime, carried between the tabs and Search for this visit.
  // svelte-ignore state_referenced_locally
  if (route.path === "movies" || route.path === "tv") view.filter = route.path === "movies" ? "movie" : "tv";
  const filter = $derived(view.filter);
  const setFilter = (f) => { view.filter = f; };
  let entries = $state(null);
  let problem = $state(null);
  let infos = $state({});

  // The library, again whenever something changes, such as a film deleted or a download finished.
  function loadLibrary() {
    get("api/library").then((d) => (entries = d.entries)).catch((err) => (problem = err.message || "Can't reach the NAS."));
  }
  $effect(() => {
    ui.version;
    loadLibrary();
  });

  // Downloads, among the titles they'll become: still on their way, as a poster each (a series' episodes share one),
  // with how far they've got. Every few seconds while something downloads, every half minute otherwise.
  let torrents = $state([]);
  async function checkDownloads() {
    try {
      if (!ui.me?.downloads) return;
      const next = (await get("api/torrents")).torrents || [];
      // One that was on its way and now isn't (finished, and so taken off the list), or reached 100%: its files are
      // in the library, so the library is fetched again, without anyone having to reopen the app.
      const was = new Map(torrents.map((t) => [t.id, t]));
      const arrived = [...was.values()].some((t) => t.progress < 1 && (!next.some((n) => n.id === t.id) || next.find((n) => n.id === t.id).progress >= 1));
      torrents = next;
      if (arrived) loadLibrary();
      // Films on their way: the app follows them in a notification until they're in.
      if (next.some((t) => t.progress < 1 && !t.error && t.status !== 0) && appCan("nasDownloading")) app.nasDownloading();
    } catch { /* the library still shows */ }
  }
  $effect(() => {
    checkDownloads();
    let ticks = 0;
    return every(3000, () => {
      ticks++;
      if (torrents.some((t) => t.progress < 1 && t.status === 4) || ticks % 10 === 0) checkDownloads();
    });
  });
  const coming = $derived.by(() => {
    const groups = new Map();
    for (const t of torrents) {
      const kind = t.kind || "movie";
      if ((t.progress >= 1 && !t.error) || (filter !== "all" && filter !== "anime" && kind !== filter)) continue;
      const d = describe(t.name);
      const key = `dl:${kind}:${norm(d.title)}`;
      if (!groups.has(key)) groups.set(key, { key, kind, title: d.title, year: kind === "movie" ? d.year || "" : "", list: [] });
      groups.get(key).list.push(t);
    }
    return [...groups.values()].map((g) => {
      const size = g.list.reduce((n, t) => n + (t.size || 0), 0);
      return {
        ...g,
        progress: size ? g.list.reduce((n, t) => n + t.progress * (t.size || 0), 0) / size : 0,
        eta: Math.max(...g.list.map((t) => t.eta)),
        paused: g.list.every((t) => t.status === 0),
        starting: g.list.every((t) => t.metadata < 1 && t.progress === 0),
        error: g.list.find((t) => t.error)?.error || "",
        speed: g.list.reduce((n, t) => n + (t.down || 0), 0),
      };
    });
  });
  const left = (s) => (s < 0 ? "" : s < 60 ? "under a minute left" : s < 3600 ? `${Math.round(s / 60)} min left` : s < 86400 ? `${Math.floor(s / 3600)} h ${Math.round((s % 3600) / 60)} min left` : "more than a day left");
  function statusOf(g) {
    if (g.error) return g.error;
    if (g.paused) return `Paused · ${Math.floor(g.progress * 100)}%`;
    if (g.starting) return "Starting…";
    return [g.list.length > 1 ? `${g.list.length} downloading` : "", left(g.eta) || "Downloading"].filter(Boolean).join(" · ");
  }

  // Managing a download, from its card: the owner's.
  const mine = $derived(ui.me?.role !== "member");
  const each = (g, action, extra = {}) => Promise.all(g.list.map((t) => post("api/torrents/action", { id: t.id, action, ...extra }))).then(checkDownloads).catch(failed);
  function downloadMenu(g, name) {
    const pct = `${Math.floor(g.progress * 100)}%`;
    if (!mine) return toast(`${name}: ${pct} · ${statusOf(g)}`);
    const other = g.kind === "tv" ? "movie" : "tv";
    openLayer("sheet", {
      title: `${name} · ${pct}${g.speed ? ` · ${bytes(g.speed)}/s` : ""}`,
      items: [
        { icon: g.paused ? "resume" : "pause", label: g.paused ? "Resume" : "Pause", run: () => each(g, g.paused ? "resume" : "pause") },
        ...(g.list.some((t) => t.programs?.length) ? [{ icon: "trash", label: "Remove program files", danger: true, run: () => each(g, "remove-programs") }] : []),
        { icon: "move", label: other === "tv" ? "Move to TV Shows" : "Move to Movies", run: () => each(g, "move", { kind: other }).then(() => toast(`Moved to ${other === "tv" ? "TV Shows" : "Movies"}`)) },
        { icon: "trash", label: "Cancel & delete", danger: true, next: () => askConfirm({
          title: `Cancel ${name}?`, text: "The download stops and what it brought so far is deleted.", action: "Cancel download",
          run: () => each(g, "delete").then(() => toast("Download cancelled")),
        }) },
      ],
    });
  }

  // Adding a download by hand: a magnet link or a .torrent file. Where it goes, the NAS works out.
  const addTorrent = (body) => post("api/torrents/add", body).then((res) => { toast(res.duplicate ? `Already downloading "${res.name}"` : "Downloading"); checkDownloads(); });
  function pickTorrentFile() {
    const input = document.createElement("input");
    input.type = "file";
    input.accept = ".torrent,application/x-bittorrent";
    input.addEventListener("change", async () => {
      const f = input.files[0];
      if (!f) return;
      if (f.size > 3_000_000) return toast("That file is too big to be a .torrent file.");
      const buf = new Uint8Array(await f.arrayBuffer());
      let bin = "";
      for (let i = 0; i < buf.length; i += 0x8000) bin += String.fromCharCode(...buf.subarray(i, i + 0x8000));
      addTorrent({ file: btoa(bin) }).catch(failed);
    });
    input.click();
  }
  // The Library's own choices, behind one button: its settings (the owner's), and adding a download by hand.
  function libraryMenu() {
    openLayer("sheet", {
      title: "Library",
      items: [
        ...(canDownload ? [{ icon: "download", label: "On this phone", run: openDownloads }] : []),
        ...(ui.me?.role === "owner" ? [{ icon: "gear", label: "Media settings", run: () => navigate("#/mediasettings") }] : []),
        ...(ui.me?.downloads ? [
          { icon: "download", label: "Magnet link", next: () => askName({ title: "Magnet link", initial: "", action: "Download", submit: (v) => addTorrent({ magnet: v.trim() }) }) },
          { icon: "file", label: "Torrent file", run: pickTorrentFile },
        ] : []),
        ...(onAndroid && !inApp ? [{ icon: "download", label: "Android app", run: () => (location.href = APK) }] : []),
      ],
    });
  }

  // Plays only in VLC on phones, iPads and browsers: a film, or any episode of a series (its quality badge turns
  // orange, VLC's colour, as its Play button does).
  const vlcOnly = (t) => t.items.some((it) => it.everywhere === false);
  // Being converted to play everywhere: its badge says how far, or that it's queued.
  $effect(() => watchConversions());
  const convBadge = (t) => {
    let q = false;
    for (const it of t.items) {
      const st = convOf(it.path);
      if (st?.kind === "now") return st.paused ? "Paused" : `${Math.floor(st.done * 100)}%`;
      if (st) q = true;
    }
    return q ? "Queued" : "";
  };
  const films = $derived(entries ? groupLibrary(entries, "movie") : []);
  const series = $derived(entries ? groupLibrary(entries, "tv") : []);
  const titles = $derived([...films, ...series]);
  // Which titles this phone can't play itself, so they show VLC's cone: asked one at a time, the NAS reading only
  // the start of each file, once.
  let needsVLC = $state({});
  $effect(() => {
    const list = titles;
    // Known already on this device: at once, before anything is asked.
    for (const t of list) {
      const k = knownPlaysHere(t.items[0]);
      if (k !== undefined && untrack(() => needsVLC[t.key]) !== !k) needsVLC[t.key] = !k;
    }
    let stop = false;
    (async () => {
      for (const t of list) {
        if (stop) return;
        if (untrack(() => t.key in needsVLC) || !t.items[0]) continue;
        const here = await playsHere(t.items[0]);
        if (!stop && here !== null) needsVLC[t.key] = !here;
      }
    })();
    return () => { stop = true; };
  });

  // Details for each title, four at a time; downloads' posters too.
  const comingKeys = $derived(coming.map((g) => g.key).join());
  $effect(() => {
    comingKeys;
    const list = [...untrack(() => coming), ...titles];
    let next = 0, live = true;
    const work = async () => {
      while (live && next < list.length) {
        const t = list[next++];
        if (untrack(() => t.key in infos)) continue;
        const info = await detailsFor(t);
        if (live) infos[t.key] = info;
      }
    };
    for (let i = 0; i < 4; i++) work();
    return () => (live = false);
  });

  const open = (t) => openLayer("media", { title: t, info: infos[t.key] || null });
  // Continue watching, first on Discover: what was started and not finished, a series by its latest episode, newest first.
  let progress = $state([]);
  $effect(() => { get("api/progress").then((d) => (progress = d.items || [])).catch(() => {}); });
  const resume = $derived.by(() => {
    const out = [], seen = new Set();
    for (const p of progress) {
      if (!p.resumeAt || !p.duration) continue;
      const t = titles.find((x) => x.items.some((it) => it.path === p.path));
      if (!t || seen.has(t.key) || (filter !== "all" && !(filter === "tv" ? series : films).includes(t))) continue;
      seen.add(t.key);
      const it = t.items.find((x) => x.path === p.path);
      out.push({ t, p, label: it?.season ? `S${it.season} E${it.episode}` : "" });
    }
    return out.slice(0, 12);
  });
  // Its best quality: from the file names, else from the pictures themselves, as the NAS read them.
  const best = (t) => {
    const n = t.items.map((i) => i.path).join(" ");
    const named = /2160p|4k|uhd/i.test(n) ? "4K" : /1080p/i.test(n) ? "1080p" : /720p/i.test(n) ? "720p" : "";
    if (named) return named;
    const rs = t.items.map((i) => i.res).filter(Boolean);
    return ["4K", "1080p", "720p", "SD"].find((r) => rs.includes(r)) || "";
  };
  // Anime: its films and series, as the film database knows them.
  const sections = $derived(filter === "anime"
    ? [["tv", "Anime series", series.filter((t) => infos[t.key]?.anime)], ["movie", "Anime films", films.filter((t) => infos[t.key]?.anime)]].filter(([, , list]) => list.length)
    : [["movie", "Films", films], ["tv", "Series", series]].filter(([k, , list]) => list.length && (filter === "all" || filter === k)));
</script>

<header class="top lib-top" class:over={tab === "discover" && !genres.picked.length}>
  <h1 class="sr-only">Media</h1>
  <div class="lib-tabs" role="tablist" aria-label="Media">
    <button role="tab" aria-selected={tab === "discover"} onclick={() => navigate("#/library/discover", { replace: true })}>Discover</button>
    <button role="tab" aria-selected={tab === "mine"} onclick={() => navigate("#/library/mine", { replace: true })}>Library{#if torrents.some((t) => t.progress < 1)}<i class="lib-tab-dot" aria-label="downloading"></i>{/if}</button>
  </div>
  <!-- At most two quiet buttons beside you: the Library's menu (with this phone's downloads) and search. -->
  {#if (tab === "mine" && mine) || ui.me?.downloads}
    <div class="glass-group">
      {#if tab === "mine" && mine}<button class="lib-more" aria-label="Library options" onclick={libraryMenu}><Icon name="more" />{#if offline.list.some((d) => d.state !== "done")}<i class="dl-dot"></i>{/if}</button>{/if}
      {#if ui.me?.downloads}<button aria-label="Find films and series" onclick={() => navigate("#/browse")}><Icon name="search" /></button>{/if}
    </div>
  {/if}
  <SettingsButton />
</header>
<div class="lib-filter" class:over={tab === "discover" && !genres.picked.length} role="radiogroup" aria-label="What to show">
  {#each [["all", "All"], ["movie", "Films"], ["tv", "Series"], ["anime", "Anime"]] as [id, label] (id)}<button role="radio" aria-checked={filter === id} onclick={() => setFilter(id)}>{label}</button>{/each}
  {#if tab === "discover"}<button class="lib-genres" class:on={genres.picked.length} aria-label={genres.picked.length ? `Genres: ${genres.picked.join(", ")}` : "Genres"} aria-haspopup="dialog" onclick={() => (genres.open = true)}>{genres.picked.length ? `Genres · ${genres.picked.length}` : "Genres"}</button>{/if}
</div>
<!-- On the Library tab, where the films on the NAS are: the Android app that plays them all -->
{#if tab === "mine"}<AppOffer />{/if}

{#if tab === "discover"}
  <Discover {entries} {filter} owned={titles}>
    {#snippet carryOn()}
      {#if resume.length}
        <h2 class="lib-row-title">Continue watching</h2>
        <div class="lib-rail cw-rail">
          {#each resume as r (r.t.key)}
            {@const info = infos[r.t.key]}
            <button class="cw-card" onclick={() => open(r.t)}>
              {#if info?.backdrop || info?.poster}<img src={info.backdrop || info.poster} alt="" loading="lazy" />{/if}
              <span class="cw-name">{info?.title || r.t.title}{r.label ? ` · ${r.label}` : ""}</span>
              <span class="cw-bar"><i style:width="{Math.min(100, (100 * r.p.resumeAt) / r.p.duration)}%"></i></span>
            </button>
          {/each}
        </div>
      {/if}
    {/snippet}
  </Discover>
{:else if problem && !entries}
  <Empty glyph="video" title="The library isn't available" text={problem} />
{:else if entries}
  {#if !titles.length && !coming.length}
    <Empty glyph="video" title="Nothing here yet" text="Find something in Discover, or search for it. It shows up here and on the TV once it's downloaded." />
  {/if}
  {#if coming.length}
    <h2 class="lib-row-title">Downloading</h2>
    <div class="lib-rail">
    {#each coming as g (g.key)}
      {@const info = infos[g.key]}
      {@const name = info?.title || g.title}
      <button class="poster title-card coming" class:paused={g.paused} class:failed={!!g.error} onclick={() => downloadMenu(g, name)}>
        <span class="poster-img">
          {#if info?.poster}<img src={info.poster} alt="" loading="lazy" />
          {:else}<span class="poster-blank" class:loading={info === undefined}>{info === undefined ? "" : g.title}</span>{/if}
          <span class="coming-pct">{g.error ? "!" : `${Math.floor(g.progress * 100)}%`}</span>
          <span class="coming-bar"><i style:width="{Math.max(g.progress * 100, 2)}%"></i></span>
        </span>
        <span class="poster-title">{name}</span>
        <span class="poster-meta" class:lvl-critical={!!g.error}>{statusOf(g)}</span>
      </button>
    {/each}
    </div>
  {/if}

  {#each sections as [kind, name, list] (kind)}
    <h2 class="lib-row-title">{name} <span>{list.length}</span></h2>
    <div class="posters titles">
      {#each list as t (t.key)}
        {@const info = infos[t.key]}
        <button class="poster title-card" onclick={() => open(t)}>
          <span class="poster-img">
            {#if info?.poster}<img src={info.poster} alt="" loading="lazy" />
            {:else}<span class="poster-blank" class:loading={info === undefined}>{info === undefined ? "" : t.title}</span>{/if}
            {#if convBadge(t)}<i class="res vlc conv">{convBadge(t)}</i>{:else if best(t)}<i class="res" class:vlc={vlcOnly(t)} title={vlcOnly(t) ? "Plays in VLC" : t.items.some((it) => it.oldCast === false) ? "Not on older Chromecast devices" : "Plays on every device"}>{best(t)}</i>{/if}
            {#if needsVLC[t.key] && !best(t)}<span class="vlc-cone" title="Plays in VLC" aria-label="Plays in VLC"><Icon name="cone" /></span>{/if}
          </span>
          <span class="poster-title">{info?.title || t.title}</span>
          <span class="poster-meta">{[info?.year || t.year, kind === "tv" ? `${t.items.length} ${t.items.length === 1 ? "episode" : "episodes"}` : info?.rating ? `★ ${info.rating.toFixed(1)}` : ""].filter(Boolean).join(" · ")}</span>
        </button>
      {/each}
    </div>
  {/each}
  {#if titles.length}<p class="tp-credit">Details and images from TMDB.</p>{/if}
{:else}
  <Skeleton kind="posters" />
{/if}
