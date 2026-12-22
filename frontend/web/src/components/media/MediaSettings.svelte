<script>
  // Media settings, the owner's: everything about films and series in one place. Downloads (the add-on, Get on every
  // title, and the sites it searches, listed and added right here), what runs on its own (nightly conversions), the
  // phones lent to convert, and the two services films use (TMDB for details, OpenSubtitles for subtitles). Secrets go in and never come back out: only whether
  // each is set, and its last few characters.
  import ThisPhone from "../common/ThisPhone.svelte";
  import Sites from "./Sites.svelte";
  import Skeleton from "../common/Skeleton.svelte";
  import { onMount } from "svelte";
  import Icon from "../common/Icon.svelte";
  import Empty from "../common/Empty.svelte";
  import { every, failed, get, post, toast, ui } from "../../helpers/state.svelte.js";
  import { goBack, navigate } from "../../helpers/state.svelte.js";
  import { askConfirm } from "../../helpers/state.svelte.js";
  import { tmdb } from "../../helpers/logic.js";

  let s = $state(null);
  let problem = $state(null);
  let ev = $state(null);
  let lent = $state([]);
  let dlCount = $state(0), cvCount = $state(0);
  const queueLine = $derived(dlCount || cvCount ? `${dlCount} downloading · ${cvCount} converting` : "Nothing waiting");
  async function refresh() {
    try {
      const d = await get("api/settings");
      s = d;
      problem = null;
    } catch (err) { problem = err.message || "Can't reach the NAS."; }
    get("api/everywhere").then((d) => (ev = d)).catch(() => {});
    get("api/helpers").then((d) => (lent = d.all || [])).catch(() => {});
    if (ui.me?.downloads) get("api/torrents").then((d) => (dlCount = (d.torrents || []).filter((t) => t.progress < 1).length)).catch(() => {});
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

  const remove = (what, url, name) => askConfirm({
    title: `Remove ${name}?`, text: what, action: "Remove",
    run: async () => { await post(url, { remove: true }); toast(`${name} removed`); refresh(); },
  });
</script>

<header class="top">
  <button class="square" aria-label="Back" onclick={goBack}><Icon name="back" /></button>
  <div class="top-title"><h1>Media settings</h1><span class="readout">Films, series and anime</span></div>
</header>

{#if problem && !s}
  <Empty glyph="info" title="Media settings aren't available" text={problem} />
{:else if s}
  {@const st = s.opensubtitles.status}
  <h2 class="lib-row-title ms-title">Downloads</h2>
  <div class="notes">
    <div class="note-item ms-row">
      <span class="person-badge share-badge"><Icon name="download" /></span>
      <span class="note-text"><span class="note-title">Downloads</span><span class="note-body">Your own search and download apps</span></span>
      <input type="checkbox" role="switch" class="switch" aria-label="Downloads" checked={!!ui.me?.downloads} onchange={(e) => setDownloads(e.currentTarget)} />
    </div>
    {#if ui.me?.downloads}
      <div class="note-item ms-row">
        <span class="person-badge share-badge"><Icon name="video" /></span>
        <span class="note-text"><span class="note-title">Get on every title</span><span class="note-body">{ui.me?.getEverywhere ? "Every film and series page" : "Only on titles you search for"}</span></span>
        <input type="checkbox" role="switch" class="switch" aria-label="Get on every title" checked={!!ui.me?.getEverywhere} onchange={(e) => setGetEverywhere(e.currentTarget.checked)} />
      </div>
      <button class="note-item ms-row" onclick={() => navigate("#/queue")}>
        <span class="person-badge share-badge"><Icon name="queue" /></span>
        <span class="note-text"><span class="note-title">Queue</span><span class="note-body">{queueLine}</span></span>
        <span class="chev"><Icon name="next" /></span>
      </button>
      <div class="note-item ms-row">
        <span class="person-badge share-badge"><Icon name="search" /></span>
        <span class="note-text"><span class="note-title">Search</span></span>
        {#if s.search.set}<span class="state lvl-good"><Icon name="check" />Connected</span>{:else}<span class="state lvl-warning"><Icon name="info" />Not set up</span>{/if}
      </div>
      <div class="note-item ms-row">
        <span class="person-badge share-badge"><Icon name="download" /></span>
        <span class="note-text"><span class="note-title">Download app</span></span>
        {#if s.torrents.set}<span class="state lvl-good"><Icon name="check" />Connected</span>{:else}<span class="state lvl-warning"><Icon name="info" />Not set up</span>{/if}
      </div>
    {/if}
  </div>
  <p class="readout ms-foot">V-alt comes with no sources and hosts nothing. Downloads uses apps you set up yourself.</p>
  {#if ui.me?.downloads && s.search.set}<Sites embedded />{/if}

  {#if ev}
    <h2 class="lib-row-title ms-title">Conversions</h2>
    <div class="notes">
      <div class="note-item ms-row">
        <span class="person-badge share-badge"><Icon name="video" /></span>
        <span class="note-text"><span class="note-title">Convert nightly</span><span class="note-body">{ev.nightly ? (ev.waiting ? `${ev.waiting} left · while the NAS is quiet` : "Everything plays everywhere") : "Makes VLC-only videos play everywhere"}</span></span>
        <input type="checkbox" role="switch" class="switch" aria-label="Convert nightly" checked={!!ev.nightly} onchange={(e) => setNightly(e.currentTarget.checked)} />
      </div>
    </div>
    <p class="readout ms-foot">Originals stay in the Trash for 3 days.</p>
  {/if}

  <h2 class="lib-row-title ms-title">Lent devices</h2>
  <div class="notes">
    {#each lent as d (d.id)}
      <div class="note-item ms-row">
        <span class="person-badge share-badge"><Icon name="phone" /></span>
        <span class="note-text"><span class="note-title">{d.device}</span><span class="note-body">{[d.who, d.done ? `${d.done} converted` : "", ago(d.seen)].filter(Boolean).join(" · ")}</span></span>
      </div>
    {:else}
      <div class="note-item ms-row"><span class="note-text"><span class="note-body">None yet. Phones with the app join by themselves.</span></span></div>
    {/each}
  </div>
  <p class="readout ms-foot">Idle, charging and on Wi-Fi, they convert films older Chromecasts can't play.</p>
  <ThisPhone />

  <h2 class="lib-row-title ms-title">Services</h2>
  <div class="cards services">
    <section class="card">
      <h2>Film details · TMDB
        {#if s.tmdb.set}<span class="state lvl-good"><Icon name="check" />Set {s.tmdb.hint}</span>{:else}<span class="state lvl-warning"><Icon name="info" />Not set up</span>{/if}
      </h2>
      <p class="sub">Posters, descriptions and ratings for Media and the TV. Everyone you've let in uses this key too.</p>
      <label class="field">{s.tmdb.set ? "Replace the key" : "API key"}<input bind:value={tmdbKey} type="password" autocomplete="off" spellcheck="false" placeholder={s.tmdb.set ? `Set · ends ${s.tmdb.hint}` : "From themoviedb.org → Settings → API"} /></label>
      {#if tmdbTest}<p class="sub svc-test" class:lvl-good={tmdbTest === "Works"}>{tmdbTest}</p>{/if}
      <div class="dialog-actions svc-actions">
        {#if s.tmdb.set}<button class="btn-soft danger" onclick={() => remove("Posters and film details will stop until a new key is added.", "api/settings/tmdb", "the TMDB key")}>Remove</button>{/if}
        {#if s.tmdb.set}<button class="pill" onclick={checkSavedTMDB}>Test</button>{/if}
        <button class="pill primary" disabled={!tmdbKey.trim()} onclick={saveTMDB}>Save</button>
      </div>
      <a class="link svc-help" href="https://www.themoviedb.org/settings/api" target="_blank" rel="noopener noreferrer">Get a free key ›</a>
    </section>

    <section class="card">
      <h2>Subtitles · OpenSubtitles
        {#if !s.opensubtitles.set}<span class="state lvl-warning"><Icon name="info" />Not set up</span>
        {:else if s.opensubtitles.checking}<span class="state"><Icon name="refresh" />Checking…</span>
        {:else if st?.error}<span class="state lvl-critical"><Icon name="info" />Problem</span>
        {:else}<span class="state lvl-good"><Icon name="check" />Set {s.opensubtitles.hint}</span>{/if}
      </h2>
      <p class="sub">Fetches subtitles when someone taps <b>Get subtitles</b> on a film or episode in Media. They're saved beside it, for every device.</p>
      {#if s.opensubtitles.set && st?.at}
        <dl class="stats">
          <dt>Last used</dt><dd>{when(st.at)}</dd>
          {#if st.loginOK != null}<dt>Account</dt><dd class:lvl-good={st.loginOK} class:lvl-critical={!st.loginOK}>{st.loginOK ? "Signed in" : "Sign-in failed"}</dd>{/if}
          {#if st.error}<dt>Problem</dt><dd class="wrap lvl-critical">{st.error}</dd>{/if}
          {#if st.remaining != null}<dt>Downloads left today</dt><dd>{st.remaining}</dd>{/if}
        </dl>
      {/if}
      <label class="field">{s.opensubtitles.set ? "Replace the API key" : "API key"}<input bind:value={os.apiKey} type="password" autocomplete="off" spellcheck="false" placeholder={s.opensubtitles.set ? `Set · ends ${s.opensubtitles.hint}` : "From opensubtitles.com → API consumers"} /></label>
      <label class="field">Username<input bind:value={os.username} autocomplete="off" spellcheck="false" placeholder={s.opensubtitles.username || "Your OpenSubtitles username"} /></label>
      <label class="field">Password<input bind:value={os.password} type="password" autocomplete="new-password" placeholder={s.opensubtitles.passwordSet ? "Saved · type to change" : "Your OpenSubtitles password"} /></label>
      <div class="field">Languages, in order<div class="fp-chips">
        {#each LANGS as [code, name] (code)}<button type="button" role="tab" aria-selected={langs.includes(code)} onclick={() => toggleLang(code)}>{name}{#if langs.includes(code)}<b>{langs.indexOf(code) + 1}</b>{/if}</button>{/each}
      </div></div>
      <div class="dialog-actions svc-actions">
        {#if s.opensubtitles.set}<button class="btn-soft danger" onclick={() => remove("Subtitles already fetched stay; no new ones will be fetched.", "api/settings/opensubtitles", "OpenSubtitles")}>Remove</button>{/if}
        {#if s.opensubtitles.set}<button class="pill" disabled={s.opensubtitles.checking} onclick={checkSubs}>Test sign-in</button>{/if}
        <button class="pill primary" disabled={!s.opensubtitles.set && !os.apiKey.trim()} onclick={saveSubs}>Save</button>
      </div>
      <a class="link svc-help" href="https://www.opensubtitles.com/en/consumers" target="_blank" rel="noopener noreferrer">Get a free API key ›</a>
    </section>

  </div>
{:else}
  <Skeleton kind="rows" />
{/if}

<style>
  .ms-title { margin: 22px 4px 8px; }
  .ms-title:first-of-type { margin-top: 6px; }
  .ms-row { align-items: center; }
  .ms-row .note-text { flex: 1; min-width: 0; }
  .ms-foot { margin: 8px 16px 0; font-size: 13px; line-height: 1.4; white-space: normal; overflow: visible; text-overflow: clip; }
</style>
