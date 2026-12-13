<script>
  // The owner's Services panel: the keys and accounts V-alt uses, and how each connection is doing. Secrets go in
  // and never come back out; the panel shows only whether each is set, and its last few characters.
  import Skeleton from "../common/Skeleton.svelte";
  import { onMount } from "svelte";
  import Icon from "../common/Icon.svelte";
  import Empty from "../common/Empty.svelte";
  import { every, failed, get, post, toast, ui } from "../../helpers/data.svelte.js";
  import { goBack, navigate } from "../../helpers/router.svelte.js";
  import { askConfirm } from "../../helpers/actions.js";
  import { tmdb } from "../../helpers/tmdb.js";

  let s = $state(null);
  let problem = $state(null);
  async function refresh() {
    try {
      const d = await get("api/settings");
      s = d;
      problem = null;
    } catch (err) { problem = err.message || "Can't reach the NAS."; }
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
        toast(a.downloads ? "Downloads add-on on" : "Downloads add-on off");
      } catch (err) { failed(err); }
    };
    if (!on) return apply();
    askConfirm({
      title: "Turn on Downloads?", action: "I understand, turn on",
      text: "V-alt doesn't provide or host any content. This add-on connects to a search service and a download client that you install and choose sources for. You're responsible for what you search for and download, and for following the copyright law where you live.",
      run: apply,
    });
  }

  const remove = (what, url, name) => askConfirm({
    title: `Remove ${name}?`, text: what, action: "Remove",
    run: async () => { await post(url, { remove: true }); toast(`${name} removed`); refresh(); },
  });
</script>

<header class="top">
  <button class="square" aria-label="Back" onclick={goBack}><Icon name="back" /></button>
  <div class="top-title"><h1>Services</h1><span class="readout">What V-alt connects to</span></div>
</header>

{#if problem && !s}
  <Empty glyph="info" title="Services aren't available" text={problem} />
{:else if s}
  {@const st = s.opensubtitles.status}
  <div class="cards services">
    <section class="card">
      <h2>TMDB · film details
        {#if s.tmdb.set}<span class="state lvl-good"><Icon name="check" />Set {s.tmdb.hint}</span>{:else}<span class="state lvl-warning"><Icon name="info" />Not set up</span>{/if}
      </h2>
      <p class="sub">Posters, descriptions and ratings for the film library, Torrents and the TV. Everyone you've let in uses this key too.</p>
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
      <h2>OpenSubtitles · subtitles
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

    <section class="card">
      <h2>Tailscale · remote access
        {#if s.tailscale.online}<span class="state lvl-good"><Icon name="check" />Online</span>{:else}<span class="state lvl-critical"><Icon name="info" />Offline</span>{/if}
      </h2>
      <dl class="stats">
        <dt>Address</dt><dd class="wrap">{s.tailscale.host}</dd>
        {#if s.tailscale.keyExpiry}
          {@const left = daysLeft(s.tailscale.keyExpiry)}
          <dt>Access expires</dt><dd class:lvl-warning={left < 30}>{new Date(s.tailscale.keyExpiry).toLocaleDateString(undefined, { day: "numeric", month: "short", year: "numeric" })}{left < 30 ? ` · ${left} days` : ""}</dd>
        {:else}<dt>Access expires</dt><dd class="lvl-good">Never</dd>{/if}
        {#if s.tailscale.certExpiry}
          {@const certLeft = daysLeft(s.tailscale.certExpiry)}
          <dt>Secure connection</dt><dd class:lvl-warning={certLeft < 14} class:lvl-good={certLeft >= 14}>{certLeft < 14 ? `Ends in ${certLeft} days: not renewing` : `Renews by itself · until ${new Date(s.tailscale.certExpiry).toLocaleDateString(undefined, { day: "numeric", month: "short", year: "numeric" })}`}</dd>
        {/if}
      </dl>
      <p class="sub">Tailscale is managed on its own site. There: turn off key expiry for this NAS, and share it with people (Machines → nas → Share).</p>
      <a class="link svc-help" href="https://login.tailscale.com/admin/machines" target="_blank" rel="noopener noreferrer">Open Tailscale's admin page ›</a>
    </section>

    <section class="card">
      <div class="addon-head">
        <h2>Downloads add-on</h2>
        <input type="checkbox" role="switch" class="switch" aria-label="Downloads add-on" checked={!!ui.me?.downloads} onchange={(ev) => setDownloads(ev.currentTarget)} />
      </div>
      <p class="sub">Find films and series through a search service and a download client that you run and set up yourself. V-alt comes with no sources.</p>
      {#if ui.me?.downloads}
      <div class="service"><span>Search across your sites</span>{#if s.search.set}<span class="state lvl-good"><Icon name="check" />Connected</span>{:else}<span class="state lvl-warning"><Icon name="info" />Not set up</span>{/if}</div>
      <div class="service"><span>Downloads</span>{#if s.torrents.set}<span class="state lvl-good"><Icon name="check" />Connected</span>{:else}<span class="state lvl-warning"><Icon name="info" />Not set up</span>{/if}</div>
      <div class="svc-links">
        <button class="btn-soft" onclick={() => navigate("#/sites")}>Choose sites</button>
        <button class="btn-soft" onclick={() => navigate("#/library/movies")}>Open Media</button>
      </div>
      {/if}
    </section>
  </div>
{:else}
  <Skeleton kind="rows" />
{/if}
