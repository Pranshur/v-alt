<script>
  // Media settings, the owner's: one short page of quiet rows, the Queue live on top, then Downloads, Conversions and
  // Services; switches act in place, the rest is one tap in (#/mediasettings/<part>): Sites, the download apps, the
  // phones helping (with this phone's own lending), and the two services films use (TMDB for details, OpenSubtitles
  // for subtitles). Secrets go in and never come back out: only whether each is set, and its last few characters.
  import ThisPhone from "../common/ThisPhone.svelte";
  import Sites from "./Sites.svelte";
  import Skeleton from "../common/Skeleton.svelte";
  import { onMount } from "svelte";
  import Icon from "../common/Icon.svelte";
  import Empty from "../common/Empty.svelte";
  import { every, failed, get, post, toast, ui } from "../../helpers/state.svelte.js";
  import { goBack, navigate, route } from "../../helpers/state.svelte.js";
  import { describe, timeLeft } from "../../helpers/logic.js";
  import { askConfirm } from "../../helpers/state.svelte.js";
  import { tmdb } from "../../helpers/logic.js";

  let s = $state(null);
  let problem = $state(null);
  let ev = $state(null);
  let lent = $state([]);
  let dlCount = $state(0), cvCount = $state(0), dlNow = $state(null), siteCount = $state(null);
  const sub = $derived(route.path || "");
  const open = (part) => navigate("#/mediasettings/" + part);
  const nowName = $derived(dlNow ? describe(dlNow.name).title : "");
  // Waiting besides the one downloading now (shown above it).
  const queueLine = $derived.by(() => {
    const more = dlNow ? dlCount - 1 : dlCount;
    if (!more && !cvCount) return dlNow ? "Nothing else waiting" : "Nothing waiting";
    return `${more}${dlNow ? " more" : ""} downloading · ${cvCount} converting`;
  });
  // The language list: the chosen first (in order), then the rest, a few until More.
  let allLangs = $state(false);
  const langList = $derived([...langs.map((c) => LANGS.find((l) => l[0] === c)).filter(Boolean), ...LANGS.filter((l) => !langs.includes(l[0]))].slice(0, allLangs ? LANGS.length : 10));
  async function refresh() {
    try {
      const d = await get("api/settings");
      s = d;
      problem = null;
    } catch (err) { problem = err.message || "Can't reach the NAS."; }
    get("api/everywhere").then((d) => (ev = d)).catch(() => {});
    get("api/helpers").then((d) => (lent = d.all || [])).catch(() => {});
    if (ui.me?.downloads) get("api/torrents").then((d) => {
      const going = (d.torrents || []).filter((t) => t.progress < 1);
      dlCount = going.length;
      dlNow = going.find((t) => t.status === 4) || null;
    }).catch(() => {});
    get("api/sites").then((d) => (siteCount = (d.sites || []).length)).catch(() => {});
    get("api/everywhere/queue").then((d) => (cvCount = (d.items || []).length + (d.now ? 1 : 0) + (d.helpers || []).length)).catch(() => {});
  }
  refresh();
  // After Check now, say what the check found once it's done: it can take a few seconds, and often there's nothing
  // to fetch, which would otherwise look like nothing happened.
  let asked = false;
  $effect(() => {
    const o = s?.opensubtitles;
    if (!asked || !o || o.checking) return;
    asked = false;
    const st = o.status || {};
    toast(st.error ? st.error : st.loginOK ? "Signed in to OpenSubtitles: it works" : "OpenSubtitles answered: it works");
  });
  // While a subtitle check runs on the NAS, look again every few seconds.
  onMount(() => every(3000, () => { if (s?.opensubtitles?.checking) refresh(); }));

  const when = (t) => (t ? new Date(t * 1000).toLocaleString(undefined, { day: "numeric", month: "short", hour: "numeric", minute: "2-digit" }) : "");
  const daysLeft = (iso) => (iso ? Math.round((Date.parse(iso) - Date.now()) / 86400000) : null);

  // TMDB
  let tmdbKey = $state("");
  let tmdbTest = $state("");
  async function testTMDB(key) {
    tmdbTest = "Checking…";
    try {
      await tmdb("configuration", {}, { key, signal: AbortSignal.timeout(8000) });
      tmdbTest = "Works";
      return true;
    } catch (err) { tmdbTest = err.status ? "TMDB didn't accept that key" : "Couldn't reach TMDB from this device"; return false; }
  }
  async function saveTMDB() {
    const key = tmdbKey.trim();
    if (!(await testTMDB(key))) return;
    try { await post("api/settings/tmdb", { key }); tmdbKey = ""; toast("TMDB key saved"); refresh(); } catch (err) { failed(err); }
  }
  async function checkSavedTMDB() {
    const d = await get("api/suggest-key").catch(() => ({}));
    if (d.key) testTMDB(d.key);
  }

  // OpenSubtitles
  const LANGS = [["en", "English"], ["hi", "Hindi"], ["ta", "Tamil"], ["te", "Telugu"], ["ml", "Malayalam"], ["kn", "Kannada"], ["bn", "Bengali"], ["mr", "Marathi"], ["es", "Spanish"], ["fr", "French"], ["de", "German"], ["it", "Italian"], ["pt", "Portuguese"], ["ja", "Japanese"], ["ko", "Korean"], ["zh", "Chinese"], ["ar", "Arabic"]];
  let os = $state({ apiKey: "", username: "", password: "", languages: null });
  const langs = $derived(os.languages ?? s?.opensubtitles.languages ?? ["en"]);
  const toggleLang = (l) => (os.languages = langs.includes(l) ? langs.filter((x) => x !== l) : [...langs, l]);
  async function saveSubs() {
    try {
      await post("api/settings/opensubtitles", { apiKey: os.apiKey, username: os.username, password: os.password, languages: langs });
      os = { apiKey: "", username: "", password: "", languages: null };
      toast("Saved. Checking with OpenSubtitles…");
      refresh();
    } catch (err) { failed(err); }
  }
  async function checkSubs() {
    try { await post("api/settings/opensubtitles/check", {}); toast("Checking with OpenSubtitles…"); await refresh(); asked = true; } catch (err) { failed(err); }
  }
  // The Downloads add-on: turned on only once its owner has read what they're responsible for.
  async function setDownloads(box) {
    const on = box.checked;
    box.checked = !on;
    const apply = async () => {
      try {
        const a = await post("api/addons", { downloads: on });
        ui.me = { ...ui.me, downloads: a.downloads };
        box.checked = a.downloads;
        toast(a.downloads ? "Downloads on" : "Downloads off");
        refresh();
      } catch (err) { failed(err); }
    };
    if (!on) return apply();
    askConfirm({
      title: "Turn on Downloads?", action: "I understand, turn on",
      text: "V-alt doesn't provide or host any content. This add-on connects to a search service and a download client that you install and choose sources for. You're responsible for what you search for and download, and for following the copyright law where you live.",
      run: apply,
    });
  }

  // Get on every film and series page, not only on titles someone searched for. Off until the owner turns it on.
  async function setGetEverywhere(on) {
    try {
      const a = await post("api/addons", { getEverywhere: on });
      ui.me = { ...ui.me, getEverywhere: a.getEverywhere };
      toast(a.getEverywhere ? "Get on every title" : "Get only on searches");
    } catch (err) { failed(err); }
  }
  async function setNightly(on) {
    try {
      await post("api/everywhere/nightly", { on });
      ev = { ...ev, nightly: on };
      toast(on ? "Converting nightly" : "Nightly conversions off");
    } catch (err) { failed(err); }
  }
  const ago = (t) => {
    if (!t) return "Not seen yet";
    const m = Math.round((Date.now() / 1000 - t) / 60);
    return m < 2 ? "Now" : m < 60 ? `${m} min ago` : m < 1440 ? `${Math.round(m / 60)} h ago` : `${Math.round(m / 1440)} d ago`;
  };

  // A lent device's state in a word or two, with the line said when it's tapped: what it's doing now, else why
  // it isn't (no space, Android stopping it, gone a while), else ready.
  const lendState = (d) => {
    const now = Date.now() / 1000, n = d.now;
    if (n) {
      const stage = n.paused ? "Waiting" : n.stage === "finishing" ? "Finishing" : n.pieces ? `Piece ${n.piece} of ${n.pieces}` : `${Math.round(n.done * 100)}%`;
      return { ok: true, warn: !!n.paused, label: stage, bar: n.done, why: n.paused ? `Waiting: ${n.why || "paused"}` : n.stage === "finishing" ? "The NAS is adding the sound" : "Converting a film" };
    }
    if (d.blocked && now - d.blocked < 86400 && d.blocked >= d.seen - 3600)
      return { ok: false, warn: false, label: "Blocked", bar: -1, why: "Android stopped V-alt starting: allow it to run in the background on the device" };
    if (!d.seen || now - d.seen > 86400) return { ok: false, warn: true, label: "Away", bar: -1, why: d.seen ? "Not heard from in over a day" : "Not seen yet" };
    const why = { "not enough free space": ["No space", "Not enough free space for a piece"], "too long to finish on battery": ["Low battery", "Waits for more battery or a charger"], "can't read 10-bit films": ["No 10-bit", "Its chip can't read the films left"] }[d.why];
    if (why) return { ok: false, warn: true, label: why[0], bar: -1, why: why[1] };
    return { ok: true, warn: false, label: "Ready", bar: -1, why: d.why === "others are converting the rest" ? "Others are converting the rest" : d.why ? "Nothing to convert" : "Ready" };
  };

  const remove = (what, url, name) => askConfirm({
    title: `Remove ${name}?`, text: what, action: "Remove",
    run: async () => { await post(url, { remove: true }); toast(`${name} removed`); refresh(); },
  });
</script>

{#snippet top(title)}
  <header class="top">
    <button class="square" aria-label="Back" onclick={goBack}><Icon name="back" /></button>
    <div class="top-title"><h1>{title}</h1></div>
  </header>
{/snippet}
{#snippet status(ok, warn, text)}
  <span class="ms-v"><i class="ms-dot" class:warn={warn} class:bad={!ok && !warn}></i>{text}</span>
{/snippet}

{#if sub === "sites"}
  <Sites />
{:else if problem && !s}
  {@render top("Media settings")}
  <Empty glyph="info" title="Media settings aren't available" text={problem} />
{:else if !s}
  {@render top("Media settings")}
  <Skeleton kind="rows" />
{:else if sub === "apps"}
  {@render top("Download apps")}
  <div class="ms-grp">
    <div class="ms-r"><span class="ms-ic"><Icon name="search" /></span><span class="ms-t"><span class="ms-nm">Search</span></span>
      {@render status(s.search.set, !s.search.set, s.search.set ? "Connected" : "Not set up")}</div>
    <div class="ms-r"><span class="ms-ic"><Icon name="download" /></span><span class="ms-t"><span class="ms-nm">Download app</span></span>
      {@render status(s.torrents.set, !s.torrents.set, s.torrents.set ? "Connected" : "Not set up")}</div>
  </div>
  <p class="ms-foot">V-alt hosts nothing. Downloads uses apps you set up.</p>
{:else if sub === "phones"}
  {@render top("Phones helping")}
  <div class="ms-grp">
    {#each lent as d (d.id)}
      {@const st = lendState(d)}
      <button class="ms-r" onclick={() => toast(st.why)}><span class="ms-ic"><Icon name="phone" /></span><span class="ms-t"><span class="ms-nm">{d.device}</span>
        <span class="ms-sub">{[d.who, d.done ? `${d.done} converted` : "", ago(d.seen)].filter(Boolean).join(" · ")}</span>
        {#if st.bar >= 0}<span class="ms-lbar"><i style="width:{Math.round(st.bar * 100)}%"></i></span>{/if}</span>
        {@render status(st.ok, st.warn, st.label)}</button>
    {:else}
      <div class="ms-r"><span class="ms-t"><span class="ms-sub">None yet. Phones with the app join by themselves.</span></span></div>
    {/each}
  </div>
  <ThisPhone />
  <p class="ms-foot">Wi-Fi only. Never on mobile data.</p>
{:else if sub === "tmdb"}
  {@render top("Film details")}
  <div class="ms-grp">
    <div class="ms-r"><span class="ms-t"><span class="ms-nm">TMDB</span><span class="ms-sub">Posters, stories and ratings</span></span>
      {@render status(s.tmdb.set, !s.tmdb.set, s.tmdb.set ? `Set · ${s.tmdb.hint}` : "Not set up")}</div>
  </div>
  <div class="ms-sec">Key</div>
  <div class="ms-grp">
    <label class="ms-field"><span>API key</span><input bind:value={tmdbKey} type="password" autocomplete="off" spellcheck="false" placeholder={s.tmdb.set ? `•••• ${s.tmdb.hint}` : "From themoviedb.org"} /></label>
  </div>
  {#if tmdbTest}<p class="ms-foot" class:lvl-good={tmdbTest === "Works"}>{tmdbTest}</p>{/if}
  <div class="ms-btns">
    {#if s.tmdb.set}<button class="pill" onclick={checkSavedTMDB}>Test</button>{/if}
    <button class="pill primary" disabled={!tmdbKey.trim()} onclick={saveTMDB}>Save</button>
  </div>
  <a class="ms-link" href="https://www.themoviedb.org/settings/api" target="_blank" rel="noopener noreferrer">Get a free key ›</a>
  {#if s.tmdb.set}<button class="ms-del" onclick={() => remove("Posters and film details will stop until a new key is added.", "api/settings/tmdb", "the TMDB key")}>Remove</button>{/if}
{:else if sub === "subtitles"}
  {@const st = s.opensubtitles.status}
  {@render top("Subtitles")}
  <div class="ms-grp">
    <div class="ms-r"><span class="ms-t"><span class="ms-nm">OpenSubtitles</span>
      <span class="ms-sub">{[st?.loginOK ? "Signed in" : st?.loginOK === false ? "Sign-in failed" : "", st?.remaining != null ? `${st.remaining} left today` : "", st?.at ? `used ${when(st.at)}` : ""].filter(Boolean).join(" · ") || "Fetched when someone taps Get subtitles"}</span></span>
      {#if !s.opensubtitles.set}{@render status(false, true, "Not set up")}
      {:else if s.opensubtitles.checking}<span class="ms-v">Checking…</span>
      {:else if st?.error}{@render status(false, false, "Problem")}
      {:else}{@render status(true, false, "Works")}{/if}</div>
  </div>
  {#if st?.error}<p class="ms-foot lvl-critical">{st.error}</p>{/if}
  <div class="ms-sec">Account</div>
  <div class="ms-grp">
    <label class="ms-field"><span>API key</span><input bind:value={os.apiKey} type="password" autocomplete="off" spellcheck="false" placeholder={s.opensubtitles.set ? `•••• ${s.opensubtitles.hint}` : "From opensubtitles.com"} /></label>
    <label class="ms-field"><span>Username</span><input bind:value={os.username} autocomplete="off" spellcheck="false" placeholder={s.opensubtitles.username || "Optional"} /></label>
    <label class="ms-field"><span>Password</span><input bind:value={os.password} type="password" autocomplete="new-password" placeholder={s.opensubtitles.passwordSet ? "••••••••" : "Optional"} /></label>
  </div>
  <div class="ms-sec">Languages, in order</div>
  <div class="ms-grp"><div class="ms-chips" role="tablist" aria-label="Languages">
    {#each langList as [code, name] (code)}<button type="button" role="tab" aria-selected={langs.includes(code)} onclick={() => toggleLang(code)}>{name}{#if langs.includes(code)}<b>{langs.indexOf(code) + 1}</b>{/if}</button>{/each}
    {#if !allLangs}<button type="button" onclick={() => (allLangs = true)}>More…</button>{/if}
  </div></div>
  <div class="ms-btns">
    {#if s.opensubtitles.set}<button class="pill" disabled={s.opensubtitles.checking} onclick={checkSubs}>Test</button>{/if}
    <button class="pill primary" disabled={!s.opensubtitles.set && !os.apiKey.trim()} onclick={saveSubs}>Save</button>
  </div>
  <a class="ms-link" href="https://www.opensubtitles.com/en/consumers" target="_blank" rel="noopener noreferrer">Get a free API key ›</a>
  {#if s.opensubtitles.set}<button class="ms-del" onclick={() => remove("Subtitles already fetched stay; no new ones will be fetched.", "api/settings/opensubtitles", "OpenSubtitles")}>Remove</button>{/if}
{:else}
  {@render top("Media settings")}
  {#if ui.me?.downloads || cvCount}
    <button class="ms-queue" onclick={() => navigate("#/queue")}>
      <span class="ms-t">
        <span class="ms-nm"><b>Queue</b></span>
        {#if dlNow}
          <span class="ms-sub">{[nowName, `${Math.floor(dlNow.progress * 100)}%`, timeLeft(dlNow.eta)].filter(Boolean).join(" · ")}</span>
          <span class="ms-qbar"><i style:width="{Math.max(2, dlNow.progress * 100)}%"></i></span>
        {/if}
        <span class="ms-sub">{queueLine}</span>
      </span>
      <span class="chev"><Icon name="next" /></span>
    </button>
  {/if}

  <div class="ms-sec">Downloads</div>
  <div class="ms-grp">
    <label class="ms-r"><span class="ms-ic"><Icon name="download" /></span><span class="ms-t"><span class="ms-nm">Downloads</span></span>
      <input type="checkbox" role="switch" class="switch" aria-label="Downloads" checked={!!ui.me?.downloads} onchange={(e) => setDownloads(e.currentTarget)} /></label>
    {#if ui.me?.downloads}
      <label class="ms-r"><span class="ms-ic"><Icon name="video" /></span><span class="ms-t"><span class="ms-nm">Get on every title</span>
        <span class="ms-sub">{ui.me?.getEverywhere ? "On every film and series" : "Off: only on searches"}</span></span>
        <input type="checkbox" role="switch" class="switch" aria-label="Get on every title" checked={!!ui.me?.getEverywhere} onchange={(e) => setGetEverywhere(e.currentTarget.checked)} /></label>
      <button class="ms-r" onclick={() => open("sites")}><span class="ms-ic"><Icon name="list" /></span><span class="ms-t"><span class="ms-nm">Sites</span></span>
        <span class="ms-v">{siteCount ?? ""}</span><span class="chev"><Icon name="next" /></span></button>
      <button class="ms-r" onclick={() => open("apps")}><span class="ms-ic"><Icon name="gear" /></span><span class="ms-t"><span class="ms-nm">Apps</span></span>
        {@render status(s.search.set && s.torrents.set, !(s.search.set && s.torrents.set), s.search.set && s.torrents.set ? "Connected" : "Not set up")}<span class="chev"><Icon name="next" /></span></button>
    {/if}
  </div>

  {#if ev}
    <div class="ms-sec">Conversions</div>
    <div class="ms-grp">
      <label class="ms-r"><span class="ms-ic"><Icon name="clock" /></span><span class="ms-t"><span class="ms-nm">Convert nightly</span>
        <span class="ms-sub">{ev.nightly ? (ev.waiting ? `${ev.waiting} left` : "All done") : "Off"}</span></span>
        <input type="checkbox" role="switch" class="switch" aria-label="Convert nightly" checked={!!ev.nightly} onchange={(e) => setNightly(e.currentTarget.checked)} /></label>
      <button class="ms-r" onclick={() => open("phones")}><span class="ms-ic"><Icon name="phone" /></span><span class="ms-t"><span class="ms-nm">Phones helping</span>
        <span class="ms-sub">Lent devices · this phone too</span></span>
        <span class="ms-v">{lent.length}</span><span class="chev"><Icon name="next" /></span></button>
    </div>
  {/if}

  <div class="ms-sec">Services</div>
  <div class="ms-grp">
    <button class="ms-r" onclick={() => open("tmdb")}><span class="ms-ic"><Icon name="star" /></span><span class="ms-t"><span class="ms-nm">Film details</span><span class="ms-sub">TMDB</span></span>
      {@render status(s.tmdb.set, !s.tmdb.set, s.tmdb.set ? "Set" : "Not set up")}<span class="chev"><Icon name="next" /></span></button>
    <button class="ms-r" onclick={() => open("subtitles")}><span class="ms-ic"><Icon name="text" /></span><span class="ms-t"><span class="ms-nm">Subtitles</span><span class="ms-sub">OpenSubtitles</span></span>
      {#if !s.opensubtitles.set}{@render status(false, true, "Not set up")}{:else if s.opensubtitles.status?.error}{@render status(false, false, "Problem")}{:else}{@render status(true, false, "Set")}{/if}<span class="chev"><Icon name="next" /></span></button>
  </div>
  <p class="ms-foot">V-alt hosts nothing. Downloads uses apps you set up.</p>
{/if}

<style>
  .ms-queue { display: flex; align-items: center; gap: 12px; width: calc(100% - 2 * var(--gutter)); margin: 4px var(--gutter) 0; padding: 14px; border-radius: 22px; background: rgba(255, 255, 255, .07); box-shadow: var(--sheen); text-align: left; color: var(--text); }
  .ms-queue b { font-weight: 600; }
  .ms-qbar { display: block; height: 4px; margin: 8px 0 5px; border-radius: 4px; background: rgba(255, 255, 255, .12); overflow: hidden; }
  .ms-qbar i { display: block; height: 100%; border-radius: 4px; background: #fff; }
  label.ms-r { cursor: pointer; }
  .ms-lbar { display: block; height: 3px; margin-top: 6px; border-radius: 3px; background: rgba(255, 255, 255, .12); overflow: hidden; }
  .ms-lbar i { display: block; height: 100%; background: #fff; }
</style>
