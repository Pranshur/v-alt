<script>
  // One film or series on the NAS, laid out like Discover's title pages: the poster up top with Play on it (in VLC's
  // orange when that's where it will play), then its story, a series' seasons and episodes (extras after them), cast
  // and more like it. Subtitles, download and delete sit beside Play, quietly.
  import Icon from "../common/Icon.svelte";
  import { convLine, convOf, refreshConversions, watchConversions } from "../../helpers/media.svelte.js";
  import Extras from "./Extras.svelte";
  import { inApp } from "../../helpers/state.svelte.js";
  import { loadMyList, onMyList, toggleMyList } from "../../helpers/media.svelte.js";
  loadMyList();
  import { canDownload, downloadOf, downloadToPhone, openDownloads, percentOf } from "../../helpers/state.svelte.js";
  import { placeOf } from "../../helpers/logic.js";
  import { sendToTV, tvSeen } from "../../helpers/media.svelte.js";
  import { bytes, changed, every, failed, fileURL, get, post, thumbURL, toast, ui } from "../../helpers/state.svelte.js";
  import { closeLayer, openLayer } from "../../helpers/state.svelte.js";
  import { askConfirm } from "../../helpers/state.svelte.js";
  import { arcEpisodes, arcsOf, asEntry, hours, knownPlaysHere, playItem, playsHere, runtimeOf, seasonDetails } from "../../helpers/media.svelte.js";
  import { tmdbDetails } from "../../helpers/media.svelte.js";
  import { party } from "../tv/TvParty.svelte";
  const mine = $derived(ui.me?.role !== "member");
  // Conversions to play everywhere: this title's, shown to everyone as they go.
  $effect(() => watchConversions());
  const convNow = $derived(title.items.map((it) => ({ it, st: convOf(it.path) })).filter((x) => x.st));
  const convShown = $derived.by(() => {
    if (!convNow.length) return null;
    const cur = convNow.find((x) => x.st.kind === "now") || convNow[0];
    const ep = series && cur.it.episode ? `E${cur.it.episode} · ` : "";
    const more = series && convNow.length > 1 ? ` · +${convNow.length - 1}` : "";
    return { st: cur.st, line: ep + convLine(cur.st) + more };
  });

  let { title, info = null } = $props();
  const series = $derived(title.kind === "tv");
  const name = $derived(info?.title || title.title);
  const year = $derived(info?.year || title.year);
  const quality = (p) => (/2160p|4k|uhd/i.test(p) ? "4K" : /1080p/i.test(p) ? "1080p" : /720p/i.test(p) ? "720p" : "");

  // Subtitles, a stage at a time, as the NAS has them: asked for, downloaded, then inside the video (or carried inside
  // by the release). Looked up on opening, and again while something is on its way, so the page always says where
  // they are, however it was left.
  let stages = $state({}); // path -> { stage, why }
  // Until the NAS has answered, a video's stage is "checking": nothing is offered or said yet, so nothing jumps.
  const stageOf = (it) => stages[it.path]?.stage || "checking";
  const fromRelease = (it) => stageOf(it) === "inside" && stages[it.path]?.why === "release";
  const canFetch = (it) => stageOf(it) === "none" || stageOf(it) === "missing";
  async function loadStages(list) {
    if (!list.length) return;
    try {
      const d = await get("api/subtitles/state?" + list.map((it) => "path=" + encodeURIComponent(it.path)).join("&"));
      Object.assign(stages, d.states || {});
    } catch { /* as they were */ }
  }
  async function getSubs(it) {
    stages[it.path] = { stage: "asked" };
    try { await post("api/subtitles/fetch", { path: it.path }); } catch (err) { stages[it.path] = { stage: "none" }; failed(err); }
  }
  const STAGE_LINE = {
    asked: "Fetching subtitles…",
    fetched: "Subtitles downloaded. They'll go inside the file when the NAS is quiet.",
    inside: "Subtitles are inside the file, so every player shows them, VLC and the TV included.",
    alongside: "Subtitles downloaded, but they couldn't go inside this file. VLC on your phone loads them alongside it.",
    release: "Subtitles came inside this file with the download, so every player shows them, VLC and the TV included.",
  };
  const EP_STAGE = { checking: "", asked: "Fetching subtitles…", fetched: "Subtitles downloaded", inside: "Subtitles inside", alongside: "Subtitles alongside", missing: "No subtitles found" };

  let runtime = $state(0);
  $effect(() => { if (!series && info) runtimeOf(info).then((m) => (runtime = m)); });
  // Genres, tagline, cast, a trailer and more like it, from the film database.
  let more = $state(null);
  $effect(() => { if (info?.id) tmdbDetails(info).then((d) => (more = d)); });

  // Series: one season at a time, with episode names from the film database. Season 0 holds the extras and specials,
  // shown last, after the seasons.
  // Anime goes by arc rather than season (Tide Seekers: First Sea … Last Isle), its episodes numbered straight through:
  // "episode 1158" is in Last Isle, whether the file said 1158 or Last Isle's own episode 3.
  let arcs = $state(null);
  $effect(() => { if (series && info?.id) arcsOf(info).then((a) => (arcs = a?.anime ? a : null)); });
  function absOf(it) {
    if (!arcs || !it.season || !it.episode) return it.episode;
    return placeOf({ season: it.season, episode: it.episode }, arcs)?.from ?? it.episode;
  }
  const seasonOf = (it) => {
    if (!arcs || !it.season) return it.season || 0;
    const n = absOf(it);
    return arcs.find((x) => n >= x.start && n <= x.end)?.n ?? it.season;
  };
  const arcName = (s) => arcs?.find((x) => x.n === s)?.name;
  const seasonNums = $derived([...new Set(title.items.map(seasonOf))].sort((a, b) => (a === 0) - (b === 0) || a - b));
  let season = $state(null);
  // The first season or arc here, and again once the arcs are known: before then, every episode looks like season 1.
  $effect(() => { if (seasonNums.length && !seasonNums.includes(season)) season = seasonNums[0]; });
  let episodes = $state(null);
  $effect(() => {
    const s = season, a = arcs?.find((x) => x.n === s);
    episodes = null;
    if (series && s) (a ? arcEpisodes(info, a) : seasonDetails(info, s)).then((m) => { if (s === season) episodes = m; });
  });
  const inSeason = $derived(title.items.filter((i) => seasonOf(i) === season).toSorted((a, b) => (absOf(a) || 0) - (absOf(b) || 0)));

  // Deleting: a film, a whole series or one episode goes to the Trash, kept 30 days. A film or series in its own
  // folder goes folder and all (subtitles and extras with it); a loose file takes its subtitles along.
  const top = (p) => p.split("/").slice(0, 2).join("/");
  const ownFolder = (it) => it.path.split("/").length > 2;
  function trashPaths(items, whole) {
    if (whole && items.every(ownFolder)) return [...new Set(items.map((it) => top(it.path)))];
    return items.flatMap((it) => [it.path, ...(it.subtitle && !it.subtitle.includes("/Subs/") ? [it.subtitle] : [])]);
  }
  function remove(items, whole, what) {
    askConfirm({
      title: `Delete ${what}?`, text: "It goes to the Trash, where it's kept for 30 days in case you change your mind.", action: "Delete",
      run: async () => {
        try {
          const res = await post("api/trash/batch", { paths: trashPaths(items, whole), confirm: true });
          if (whole) await closeLayer();
          changed();
          toast(`${what} moved to Trash`, { label: "Undo", run: async () => { await post("api/restore/batch", { ids: res.ids }); changed(); } });
        } catch (err) { failed(err); }
      },
    });
  }

  // Played here when this browser plays it with its sound; otherwise in VLC, which plays everything. Nobody has to
  // guess which. VLC keeps its own place in a film and tells nobody, so opening it there is noted.
  // The player shows the film's name, or the episode's and where it sits in the series, not the file's.
  const titled = (it, ep) => ({ ...asEntry(it), title: series ? label(it, ep) : name, still: ep?.still || (series ? thumbURL(it.path, it.mtime) : ""),
    detail: series ? name + (it.season ? ` · Season ${it.season}` : " · Extra") : [year, quality(it.path)].filter(Boolean).join(" · ") });
  // A series' episodes after this one, in order: the app's player goes on to them (Next, and Up next at the end).
  const after = (it) => {
    if (!series || !it.episode) return [];
    const order = title.items.filter((x) => x.episode).sort((a, b) => (a.season || 0) - (b.season || 0) || a.episode - b.episode);
    const i = order.indexOf(it);
    return i < 0 ? [] : order.slice(i + 1, i + 40).map((x) => titled(x, episodes?.get(absOf(x))));
  };
  // The app's player, upright, shows the story and More like this below the film, or a series' next episodes.
  const aboutTitle = () => ({ kind: series ? "tv" : "movie", title: name, meta: meta.filter(Boolean).join(" · "), genres: more?.genres?.join(" · ") || "",
    tagline: more?.tagline || "", overview: info?.overview || "", poster: info?.poster || "", backdrop: info?.backdrop || "" });
  const similarTitles = () => (more?.similar || []).map((x) => ({ id: x.id, kind: x.kind, title: x.title, year: x.year || "", poster: x.poster || "", posterLarge: x.posterLarge || "", backdrop: x.backdrop || "", rating: x.rating || 0, overview: x.overview || "" }));
  const play = (it, ep) => playItem(it, { ...titled(it, ep), queue: after(it), about: aboutTitle(), similar: similarTitles() });
  // svelte-ignore state_referenced_locally
  // The Android app plays everything itself; elsewhere, what this browser can't play goes to VLC.
  let inVLC = $state(!inApp && knownPlaysHere(title.items[0]) === false);
  $effect(() => { if (!inApp && !series && first) playsHere(first).then((here) => (inVLC = here === false)); });
  // In the app, kept on the phone to watch anywhere; on the web, a plain file download.
  function download(it, ep = null) {
    if (!canDownload) { location.href = fileURL(asEntry(it), true); return; }
    if (downloadOf(it.path)) { openDownloads(); return; }
    downloadToPhone(it, {
      title: it.episode ? ep?.name || "" : name,
      detail: [year, quality(it.path)].filter(Boolean).join(" · "),
      show: series ? name : "",
      season: it.season || 0,
      episode: it.episode ? absOf(it) : 0,
      poster: series ? ep?.still || "" : info?.poster || "",
      subtitle: it.subtitle || "",
    });
    toast("Downloading. Watch it any time in Downloads.", { label: "Downloads", run: openDownloads });
  }
  function downloadSeason() {
    const todo = seasonEps.filter((it) => !downloadOf(it.path));
    for (const it of todo) download(it, episodes?.get(absOf(it)) || episodes?.get(it.episode));
    if (!todo.length) openDownloads();
  }
  const first = $derived(title.items[0]);
  const fileTitle = (it) => it.path.split("/").pop().replace(/\.[^.]+$/, "").replace(/[._]+/g, " ");
  const label = (it, ep) => (it.episode ? `${absOf(it)}. ` : "") + (ep?.name || fileTitle(it));

  // The videos whose subtitles this page shows: the film, or the season's episodes.
  const seasonEps = $derived(inSeason.filter((it) => it.episode));
  const shown = $derived(series ? seasonEps : [first]);
  $effect(() => {
    const list = shown;
    loadStages(list);
    let tick = 0;
    // Quickly while fetching; slowly while waiting to go inside, which happens when the NAS is quiet.
    return every(5000, () => {
      tick++;
      if (list.some((it) => stageOf(it) === "asked") || (tick % 6 === 0 && list.some((it) => stageOf(it) === "fetched"))) loadStages(list);
    });
  });
  // A series' season: one CC for all of it, and a line saying how its episodes stand.
  const seasonCC = $derived(!seasonEps.length ? "none" : seasonEps.some((it) => stageOf(it) === "checking") ? "checking" : seasonEps.some((it) => stageOf(it) === "asked") ? "asked"
    : seasonEps.some(canFetch) ? "none" : seasonEps.every((it) => stageOf(it) === "inside") ? "inside" : "fetched");
  const seasonLine = $derived.by(() => {
    const n = (st) => seasonEps.filter((it) => stageOf(it) === st).length;
    if (seasonEps.length && seasonEps.every(fromRelease)) return "came inside the files with the download";
    return [[n("inside"), "inside"], [n("fetched"), "downloaded, going inside"], [n("asked"), "fetching"], [n("alongside"), "alongside"], [seasonEps.filter(canFetch).length, "without"]]
      .filter(([k]) => k).map(([k, what]) => `${k} ${what}`).join(" · ");
  });
  function getSeasonSubs() {
    const missing = seasonEps.filter(canFetch);
    if (!missing.length) return;
    toast(`Getting subtitles for ${missing.length} ${missing.length === 1 ? "episode" : "episodes"}`);
    for (const it of missing) getSubs(it);
  }

  // A series plays from its first episode; the extras come after the seasons.
  const firstEpisode = $derived(title.items.find((i) => i.season > 0) || title.items[0]);
  const meta = $derived(series
    ? ["Series", year, `${seasonNums.filter((n) => n > 0).length || 1} ${arcs ? (seasonNums.filter((n) => n > 0).length === 1 ? "arc" : "arcs") : seasonNums.filter((n) => n > 0).length === 1 ? "season" : "seasons"}`, `${title.items.length} ${title.items.length === 1 ? "episode" : "episodes"}`, info?.rating ? `★ ${info.rating.toFixed(1)}` : ""]
    : ["Film", year, runtime ? hours(runtime) : "", info?.rating ? `★ ${info.rating.toFixed(1)}` : ""]);
  // Its quality as a badge at the end of that line, as on its poster: green when it plays on every device.
  const filmQuality = $derived(series ? "" : quality(first.path) || (fmt?.height >= 1500 ? "4K" : fmt?.height >= 780 ? "1080p" : fmt?.height >= 520 ? "720p" : fmt?.height ? "SD" : ""));
  const poster = $derived(info?.poster ? info.poster.replace("/w342/", "/w780/") : "");

  // Everything else about the title, in one menu beside Play.
  // Play on TV, from where it was left: offered once there's a TV.
  let tvHere = $state(false);
  tvSeen().then((s) => (tvHere = s >= 0));
  async function onTV(it) {
    try {
      const how = await sendToTV({ path: it.path });
      toast(how === "playing" ? "Playing on your TV" : "Sent to your TV. Go to Home on the TV and it starts there.");
    } catch (err) { failed(err); }
  }
  // Written again as an MP4 every phone and browser plays, overnight-style: when the NAS is quiet, the original kept in
  // the Trash for 30 days.
  async function everywhere() {
    try {
      const { queued, pending } = await post("api/everywhere", { paths: title.items.map((it) => it.path) });
      refreshConversions();
      toast(queued ? `${queued === 1 ? "It" : `${queued} files`} will play on every device once the NAS is quiet. The original stays in the Trash for 30 days.`
        : pending ? "It's already being made to play on every device. It'll be done once the NAS is quiet." : "This already plays on every device.");
    } catch (err) { failed(err); }
  }

  // Whether the film already plays on every device (phones, iPads, browsers, Chromecast devices) as it is: an MP4 with H.264
  // or Apple-tagged HEVC picture and AAC or MP3 sound. Said with a badge; the offer to convert it is then left out.
  let fmt = $state(null);
  let fmtOf = "";
  $effect(() => {
    // Asked once per film, not again each time the page's list refreshes (by then the file may have been moved).
    if (series || !first || first.path === fmtOf) return;
    fmtOf = first.path;
    get("api/media/format?path=" + encodeURIComponent(first.path)).then((f) => (fmt = f)).catch(() => {});
  });
  // Whether it plays everywhere is the NAS's to say (package playable), not worked out again here.
  const everywhereNow = $derived(!!fmt?.everywhere);

  // Watch together: what Play would play (the episode it's up to, for a series), and the episode after it.
  function together() {
    const it = series ? firstEpisode : first;
    const items = title.items, nx = series ? items[items.indexOf(it) + 1] : null;
    const t = (x) => (series ? `${name} · ${label(x, episodes?.get(absOf(x)))}` : name);
    party.picking = { path: it.path, title: t(it), next: nx ? { path: nx.path, title: t(nx) } : null };
  }

  function pageMenu() {
    openLayer("sheet", {
      title: name,
      items: [
        ...(ui.me?.media ? [{ icon: "users", label: "Watch together", run: together }] : []),
        ...(!series && tvHere ? [{ icon: "tv", label: "Play on TV", run: () => onTV(first) }] : []),
        ...(!series && canFetch(first) ? [{ icon: "text", label: "Get subtitles", run: () => getSubs(first) }] : []),
        ...(!series ? [{ icon: "download", label: canDownload ? (downloadOf(first.path) ? "See in Downloads" : "Download") : "Download to this device", run: () => download(first) }] : []),
        ...(series && canDownload && seasonEps.length ? [{ icon: "download", label: season ? `Download ${arcName(season) || "season " + season}` : "Download all episodes", run: downloadSeason }] : []),
        // Not yet asked for: offered. Waiting for the night: it can go first, now. Converting, or asked for already: not again.
        ...(mine && !everywhereNow && !convShown ? [{ icon: "video", label: "Play everywhere", run: everywhere }] : []),
        ...(mine && convShown && convNow.every((x) => x.st.kind === "queued" && x.st.how === "auto") ? [{ icon: "video", label: "Convert now", run: everywhere }] : []),
        ...(more?.trailer ? [{ icon: "play", label: "Trailer", run: () => window.open(more.trailer, "_blank", "noopener") }] : []),
        ...(mine ? [{ icon: "trash", label: series ? "Delete series" : "Delete film", danger: true, next: () => remove(title.items, true, name) }] : []),
      ],
    });
  }

  // An episode's other choices, kept off the row so the list stays calm.
  function episodeMenu(it, ep) {
    openLayer("sheet", {
      title: label(it, ep),
      items: [
        ...(tvHere ? [{ icon: "tv", label: "Play on TV", run: () => onTV(it) }] : []),
        ...(canFetch(it) ? [{ icon: "text", label: "Get subtitles", run: () => getSubs(it) }] : []),
        { icon: "download", label: canDownload ? (downloadOf(it.path) ? "See in Downloads" : "Download") : "Download to this device", run: () => download(it, ep) },
        ...(mine ? [{ icon: "trash", label: "Delete", danger: true, next: () => remove([it], false, it.episode ? `episode ${it.episode}` : fileTitle(it)) }] : []),
      ],
    });
  }
  // Its poster lights the page behind and below it.
  import { route as glowRoute, setGlow } from "../../helpers/state.svelte.js";
  $effect(() => { const p = poster; if (p) setGlow(glowRoute.view, { img: p }); });
</script>

<!-- Download, in the app: an arrow; a ring filling as it comes; a tick once it's on the phone. -->
{#snippet dl(it, ep, cls)}
  {@const d = downloadOf(it.path)}
  {#if !d}
    <button class="{cls} dl-btn" aria-label="Download {it.episode ? label(it, ep) : name}" onclick={() => download(it, ep)}><Icon name="download" /></button>
  {:else if d.state === "done"}
    <button class="{cls} dl-btn done" aria-label="Downloaded. Open Downloads" onclick={openDownloads}><Icon name="check" /></button>
  {:else}
    <button class="{cls} dl-btn going" class:stuck={d.state === "failed" || d.state === "paused" || d.state === "waiting"} aria-label="Downloading, {percentOf(d)}%. Open Downloads" onclick={openDownloads}>
      <svg viewBox="0 0 24 24" class="dl-ring"><circle cx="12" cy="12" r="9" /><circle cx="12" cy="12" r="9" class="dl-fill" style:stroke-dashoffset={56.55 * (1 - percentOf(d) / 100)} /></svg>
    </button>
  {/if}
{/snippet}

<!-- CC beside Play: a button only when there's something to fetch; otherwise a mark that says where they are. -->
{#snippet cc(stage, label, fetch)}
  {#if stage === "none" || stage === "missing"}
    <button class="tool media-subs" data-stage={stage} aria-label={label} onclick={fetch}><span class="cc-badge">CC</span><span>Subtitles</span></button>
  {:else}
    <span class="tool cc-mark s-{stage}" data-stage={stage} role="img" aria-label={label}>{#if stage === "asked"}<span class="subs-spin"></span>{:else}<span class="cc-badge">CC</span>{/if}<span>{stage === "asked" ? "Fetching" : "Subtitles"}</span></span>
  {/if}
{/snippet}

<!-- Download, full width under Play, in the app: what it'll do, then how far it's got, filling as it comes. -->
{#snippet bigDownload(it)}
  {@const d = downloadOf(it.path)}
  {#if !d}
    <button class="title-dl" onclick={() => download(it)}><Icon name="download" />Download</button>
  {:else if d.state === "done"}
    <button class="title-dl done" onclick={openDownloads}><Icon name="check" />Downloaded</button>
  {:else}
    <button class="title-dl going" class:stuck={d.state === "failed" || d.state === "paused" || d.state === "waiting"} style:--pct="{percentOf(d)}%" onclick={openDownloads}>
      <span class="title-dl-fill"></span><span class="title-dl-text">{d.state === "waiting" ? "Waiting for a connection" : d.state === "paused" ? "Paused" : d.state === "failed" ? "Couldn't download" : "Downloading"} · {percentOf(d)}%</span>
    </button>
  {/if}
{/snippet}

<div class="title-page media-page dp" role="dialog" aria-modal="true" aria-label={name}>
  <section class="dp-hero" style:--poster={poster ? `url("${poster}")` : "none"} style:--backdrop={info?.backdrop ? `url("${info.backdrop}")` : "none"}>
    <button class="round tp-back" aria-label="Back" onclick={() => closeLayer()}><Icon name="back" /></button>
    <div class="dp-hero-text">
      <h2>{name}</h2>
      <p class="lib-meta">{meta.filter(Boolean).join(" · ")}{#if filmQuality}<i class="q-badge" class:vlc={!!fmt?.video && !everywhereNow} title={fmt?.video && !everywhereNow ? "Plays in VLC" : undefined}>{filmQuality}</i>{/if}{#if fmt?.video === "hevc"}<span class="lib-note"> · Not on older Chromecast devices</span>{/if}</p>
      {#if more?.genres.length}<p class="dp-genres">{more.genres.join(" · ")}</p>{/if}
      {#if convShown}
        <!-- Being converted to play everywhere: a quiet line, a small ring filling as it goes -->
        <p class="conv-line" role="status"><i class="conv-ring" class:idle={convShown.st.kind !== "now" || convShown.st.paused} style:--pct="{convShown.st.kind === 'now' ? Math.floor(convShown.st.done * 100) : 0}%"></i>{convShown.line}</p>
      {/if}
      <!-- Play, then Download (in the app), then the quieter things as labelled icons in one row. -->
      <div class="title-actions">
        {#if series}
          <button class="lib-play media-play" aria-label="Play {label(firstEpisode, null)}" onclick={() => play(firstEpisode, episodes?.get(absOf(firstEpisode)))}><Icon name="play" />Play{#if arcs && firstEpisode.episode}{" "}{arcs.length === 1 ? "Episode" : "Ep"} {absOf(firstEpisode)}{:else if firstEpisode.season && seasonNums.length <= 1 && firstEpisode.episode}{" "}Episode {firstEpisode.episode}{:else if firstEpisode.season}{" "}S{firstEpisode.season}{firstEpisode.episode ? ` E${firstEpisode.episode}` : ""}{/if}</button>
        {:else}
          <button class="lib-play media-play" class:vlc={inVLC} aria-label={inVLC ? "Play in VLC" : "Play"} onclick={() => play(first)}><Icon name="play" />Play{#if inVLC}<span class="play-cone"><Icon name="cone" /></span>{/if}</button>
          {#if canDownload}{@render bigDownload(first)}{/if}
        {/if}

        <div class="title-tools">
          {#if info?.id}
            <button class="tool mylist-btn" class:on={onMyList(info.id)} aria-pressed={onMyList(info.id)} aria-label={onMyList(info.id) ? "Remove from My List" : "Add to My List"} onclick={() => toggleMyList({ ...info, kind: info.id.split(":")[0] })}>
              <Icon name={onMyList(info.id) ? "check" : "plus"} /><span>My List</span>
            </button>
          {/if}
          {#if series}
            {#if seasonEps.length}{@render cc(seasonCC, seasonCC === "inside" ? `Season ${season} has subtitles inside` : seasonCC === "asked" ? "Fetching subtitles" : seasonCC === "fetched" ? "Subtitles downloaded, going inside" : `Get subtitles for season ${season}`, getSeasonSubs)}{/if}
            {#if canDownload && seasonEps.length}<button class="tool" onclick={downloadSeason}><Icon name="download" /><span>{seasonEps.every((it) => downloadOf(it.path)) ? "Downloaded" : "Download"}</span></button>{/if}
          {:else}
            {@const st = stageOf(first)}
            {@render cc(st, fromRelease(first) ? STAGE_LINE.release : STAGE_LINE[st] || "Get subtitles", () => getSubs(first))}
          {/if}
          {#if more?.trailer}<a class="tool" href={more.trailer} target="_blank" rel="noopener noreferrer"><Icon name="video" /><span>Trailer</span></a>{/if}
          <button class="tool" aria-label="More" onclick={pageMenu}><Icon name="more" /><span>More</span></button>
        </div>
      </div>
    </div>
  </section>
  <div class="dp-body">
    {#if !series && (stageOf(first) === "asked" || stageOf(first) === "missing")}
      {@const st = stageOf(first)}
      <p class="subs-state s-{st}">{#if st === "asked"}<span class="subs-spin"></span>{:else}<span class="cc-badge">CC</span>{/if}{st === "missing" ? stages[first.path]?.why || "No subtitles found for this one yet." : fromRelease(first) ? STAGE_LINE.release : STAGE_LINE[st]}</p>
    {/if}
    {#if more?.tagline}<p class="dp-tagline">{more.tagline}</p>{/if}
    {#if info?.overview}<p class="dp-about">{info.overview}</p>{/if}

    {#if series}
      {#if seasonNums.length > 1}
        <div class="tp-season-bar media-seasons">
          <label class="tp-season">
            <select value={season} onchange={(ev) => (season = +ev.currentTarget.value)} aria-label={arcs ? "Arc" : "Season"}>
              {#each seasonNums as s (s)}<option value={s}>{s ? arcName(s) || `Season ${s}` : "Extras"}</option>{/each}
            </select>
            <Icon name="next" />
          </label>
        </div>
      {:else if season}<h3 class="lib-row-title">{arcName(season) || `Season ${season}`}</h3>{/if}
      {#if seasonEps.length && seasonLine}<p class="subs-state s-{seasonCC}"><span class="cc-badge">CC</span>Subtitles: {seasonLine}</p>{/if}
      <div class="episodes">
        {#each inSeason as it (it.path)}
          {@const ep = season ? episodes?.get(absOf(it)) || episodes?.get(it.episode) : null}
          {@const still = ep?.still || thumbURL(it.path, it.mtime)}
          <div class="episode">
            <button class="episode-open" onclick={() => play(it, ep)} aria-label="Play {label(it, ep)}">
              <span class="episode-still" style:background-image={`url("${still}")`}><Icon name="play" /></span>
              <span class="episode-text">
                <b>{label(it, ep)}</b>
                {#if ep?.overview}<small>{ep.overview}</small>{/if}
                <small class="episode-meta">{[ep?.runtime ? hours(ep.runtime) : "", quality(it.path), bytes(it.size), EP_STAGE[stageOf(it)] || ""].filter(Boolean).join(" · ")}</small>
              </span>
            </button>
            {#if canDownload}{@render dl(it, ep, "ep-dl")}{/if}
            <button class="more" aria-label="More for {label(it, ep)}" onclick={() => episodeMenu(it, ep)}><Icon name="more" /></button>
          </div>
        {/each}
      </div>
    {/if}

    <Extras {more} />
    {#if info}<p class="tp-credit">Details and images from TMDB.</p>{/if}
  </div>
</div>
