<script>
  // The video player: the picture, and over it only what's needed, fading away while it plays. Tap to bring the
  // controls back, double-tap either side to skip ten seconds, hold for double speed, swipe up for the scenes, drag
  // the bar to move through it.
  import { inLibrary } from "../../helpers/logic.js";
  import { onMount, untrack } from "svelte";
  import Icon from "../common/Icon.svelte";
  import { canThumb, fileURL, get, leaving, poll, post, thumbURL, toast, ui } from "../../helpers/state.svelte.js";
  import { playInVLC } from "../../helpers/state.svelte.js";
  import { prefs, setPref } from "../../helpers/state.svelte.js";
  import { loadCues } from "../../helpers/logic.js";
  import { castControls, castToTV } from "../../helpers/logic.js";
  import { sendToTV, tvSeen } from "../../helpers/media.svelte.js";

  let { entry, subs = [], onclose, onmore = null } = $props();
  let video = $state(), shell = $state(), bar = $state(), frame = $state(), strip = $state();
  let playing = $state(false), waiting = $state(true), shown = $state(true);
  let time = $state(0), duration = $state(0), buffered = $state(0);
  let captions = $state(true), full = $state(false), seeking = $state(false);
  let silent = $state(false), broken = $state(false);
  let hint = $state(null); // a double-tap skip, shown for a moment: { side, n }
  let subsOpen = $state(false); // the subtitle choices: on or off, size, colour
  let cueText = $state(""); // the subtitle line on screen now
  let holding = $state(false); // held down: playing at double speed
  let stripOpen = $state(false); // the scenes, swiped up

  // The film, or its MP4 once it's been made ready for a TV (the original is then gone).
  let moved = $state(null);
  const here = $derived(moved ? { ...entry, path: moved, name: moved.slice(moved.lastIndexOf("/") + 1) } : entry);
  const title = $derived(entry.title || entry.name.replace(/\.[^.]+$/, "").replace(/[._]+/g, " "));
  const library = $derived(inLibrary(entry.path));
  const clock = (s) => {
    s = Math.max(0, Math.floor(s || 0));
    const h = Math.floor(s / 3600), m = Math.floor((s % 3600) / 60), sec = String(s % 60).padStart(2, "0");
    return h ? `${h}:${String(m).padStart(2, "0")}:${sec}` : `${m}:${sec}`;
  };
  const pct = (v) => (duration ? Math.min(100, (v / duration) * 100) : 0);

  // The controls stay while paused, and fade a few seconds into playing.
  let hideTimer;
  function poke() {
    shown = true;
    clearTimeout(hideTimer);
    if (playing && !seeking && !stripOpen && !tv) hideTimer = setTimeout(() => (shown = false), 2800);
  }
  $effect(() => { if (playing) poke(); else { clearTimeout(hideTimer); shown = true; } });

  // While it plays on the TV, the controls steer the TV, and the phone stays paused.
  let tv = $state(null); // { device, paused } while casting
  let tvCtl = null;
  const shownPlaying = $derived(tv ? !tv.paused : playing);
  const toggle = () => {
    if (tvCtl) tvCtl.toggle();
    else if (video.paused) video.play().catch(() => {});
    else video.pause();
    poke();
  };
  const skip = (s) => {
    const to = Math.max(0, Math.min(duration || 0, (tvCtl ? time : video.currentTime) + s));
    if (tvCtl) { time = to; tvCtl.seek(to); } else video.currentTime = to;
    poke();
  };
  function followTV() {
    tvCtl = castControls((st) => {
      if (!st.connected) { leaveTV(st.time); return; }
      tv = { device: st.device, paused: st.paused };
      if (!seeking) time = st.time;
      if (st.duration) duration = st.duration;
    }, `${prefs.subSize}|${prefs.subColor}`);
  }
  // Back from the TV: the phone picks up where the TV was.
  function leaveTV(at) {
    tvCtl?.off();
    tvCtl = null;
    tv = null;
    if (at && video) video.currentTime = at;
    poke();
  }
  // Cast to a TV with the phone's own picker (Chromecast, or AirPlay on an iPhone). Chrome's own big cast button
  // stays off the picture: remote playback is only allowed while this one is asked for, or while casting.
  const canCast = "remote" in HTMLMediaElement.prototype || "webkitShowPlaybackTargetPicker" in HTMLVideoElement.prototype;
  // A film from the library goes to the TV by a private link it can reach from anywhere, so a TV off the NAS's
  // network (an older Chromecast) plays it too; one an older Chromecast can't play as it is can be made ready.
  let prep = $state(null); // { why, changes, state, done, error } while offering or preparing that
  async function directLink() {
    if (!library) return null;
    const on = captions && chosenSub ? chosenSub : null;
    let d;
    try {
      d = await post("api/cast/link", { path: here.path, track: on?.stream ?? null });
    } catch (err) {
      // 409: the TV can't play it as it is; the answer says why, and whether it can be made ready.
      if (err?.status === 409) blocked = err.data;
      return null;
    }
    if (!d.url) return null;
    const tracks = d.tracks.map((t) => ({ url: t.url, lang: t.lang, name: t.name, key: subKey(t) }));
    return { url: d.url, tracks, active: on ? tracks.findIndex((t) => t.key === subKey(on)) : -1 };
  }
  let blocked = null;
  let castKeys = []; // the subtitles the TV was given, in order, by subKey
  async function castIt() {
    poke();
    // Google's Cast first, where Chrome has it: the TV gets the film with its subtitles on, from where it is now.
    blocked = null;
    try {
      let tracks = subs.map((x) => ({ url: subURL(x), lang: x.lang, name: x.label, key: subKey(x) }));
      const how = await castToTV({
        url: fileURL(here), name: here.name, title, start: video?.currentTime || 0, size: prefs.subSize, color: prefs.subColor,
        tracks, active: captions && chosenSub ? subs.indexOf(chosenSub) : -1,
        direct: async () => { const l = await directLink(); if (l) tracks = l.tracks; return l; },
      });
      castKeys = tracks.map((t) => t.key);
      if (how === "cast") { video?.pause(); followTV(); toast(captions && chosenSub ? "Playing on the TV, with subtitles" : "Playing on the TV"); return; }
      if (how === "cancelled") return;
      if (how === "failed") {
        if (blocked?.prepare) prep = { why: blocked.error, changes: blocked.changes || [], state: "" };
        else toast(blocked?.error || "The TV couldn't play that. VLC can cast it instead.");
        return;
      }
    } catch {
      toast("The TV couldn't play that. VLC can cast it instead.");
      return;
    }
    // Elsewhere: the browser's own picker (AirPlay on an iPhone).
    try {
      video.disableRemotePlayback = false;
      if (video.webkitShowPlaybackTargetPicker) return video.webkitShowPlaybackTargetPicker();
      await video.remote.prompt();
    } catch (err) {
      if (err?.name !== "AbortError") toast("No TV to cast to was found.");
    } finally {
      if (video.remote && video.remote.state === "disconnected") video.disableRemotePlayback = true;
    }
  }
  // Making the film one an older Chromecast plays: the NAS repackages it, a few minutes, and it's cast again.
  async function prepare() {
    prep = { ...prep, state: "working", done: 0, error: "" };
    try {
      await post("api/cast/prepare", { path: here.path });
    } catch (err) {
      prep = { ...prep, state: "failed", error: err.message };
      return;
    }
    const from = here.path;
    try {
      const d = await poll(async (signal) => {
        if (!prep) return { state: "left" };
        const d = await get(`api/cast/prepare?path=${encodeURIComponent(from)}`, { signal });
        if (d.state !== "working") return d;
        prep = { ...prep, done: d.done };
      }, { every: 1500, within: 30 * 60_000, signal: closed });
      if (d.state === "left" || !prep) return;
      if (d.state === "done") {
        const at = video?.currentTime || 0;
        moved = d.new;
        prep = { ...prep, state: "done", done: 1 };
        queueMicrotask(() => { if (video) video.currentTime = at; });
        return;
      }
      prep = { ...prep, state: "failed", error: d.error || "That didn't work." };
    } catch (err) {
      if (err?.name !== "AbortError" && prep) prep = { ...prep, state: "failed", error: err.message };
    }
  }
  const closed = leaving();

  // Play on TV: your TV's own player takes it from here, straight from the NAS, from this spot, with these subtitles
  // (or none); this one pauses. Offered for films and episodes, once there's a TV.
  let tvHere = $state(false);
  // svelte-ignore state_referenced_locally
  if (library) tvSeen().then((s) => (tvHere = s >= 0));
  let sending = $state(false);
  async function playOnTV() {
    poke();
    sending = true;
    const subtitle = !captions || !chosenSub ? "" : chosenSub.stream == null ? chosenSub.path : null;
    try {
      const how = await sendToTV({ path: here.path, resume: video?.currentTime || 0, subtitle });
      video?.pause();
      toast(how === "playing" ? "Playing on your TV" : "Sent to your TV. Go to Home on the TV and it starts there.");
    } catch (err) {
      toast(err.message || "The TV couldn't be reached.");
    }
    sending = false;
  }
  // The language wanted first, as the NAS's owner chose it (NAS → Services → Subtitles).
  const wanted = $derived(ui.me?.lang || "en");
  const vlc = () => { video?.pause(); playInVLC({ ...entry, subtitle: entry.subtitle || subs.find((x) => x.lang === wanted && x.stream == null)?.path }); };

  // A subtitle is a file beside the video, or a track inside it (pulled out as text by the NAS); either way V-alt
  // draws it, so its size and colour are the viewer's.
  const subKey = (x) => (x.stream != null ? `${x.path}#${x.stream}` : x.path);
  const subURL = (x) => `api/subtitle.vtt?path=${encodeURIComponent(x.path)}${x.stream != null ? `&stream=${x.stream}` : ""}`;
  // Which subtitles: picked in the panel, else those in the language wanted first, else the first.
  let picked = $state(null);
  // One choice per language: a film can come with the same subtitles twice (the release's, and a downloaded copy).
  const choices = $derived(subs.filter((x, i) => subs.findIndex((y) => (y.label || y.lang) === (x.label || x.lang)) === i));
  const chosenSub = $derived(choices.find((x) => subKey(x) === picked) || choices.find((x) => x.lang === wanted) || choices[0] || null);
  // On the TV, the same choices, as they change.
  $effect(() => {
    const index = captions && chosenSub ? castKeys.indexOf(subKey(chosenSub)) : -1, size = prefs.subSize, color = prefs.subColor;
    if (tv) untrack(() => tvCtl)?.subtitles(index, size, color);
  });

  // Subtitles: the English ones, or the first, are on unless switched off. V-alt draws them itself, over the picture,
  // so their size, colour and place are the same on every phone (Android's own drawing ignores the size).
  // V-alt reads the subtitles itself (fetched once, kept for the visit) and shows each line in step with the film:
  // the browser's own subtitle tracks aren't used at all, so nothing switches them on or off behind V-alt's back
  // (Safari does, by its caption settings) and on and off take effect at once. A file's own tracks stay off.
  let cues = $state(null); // the chosen subtitles, as [start, end, text], in order; null while they come
  let cuesFor = "";
  $effect(() => {
    const x = captions ? chosenSub : null;
    const url = x ? subURL(x) : "";
    if (url === cuesFor) return;
    cuesFor = url;
    cues = null;
    cueText = "";
    if (!url) return;
    loadCues(url).then((list) => { if (cuesFor === url) { cues = list; showCue(); } }).catch(() => { if (cuesFor === url) cues = []; });
  });
  function showCue() {
    if (!captions || !cues?.length || !video) { cueText = ""; return; }
    const t = video.currentTime;
    // The last cue starting at or before now, and any before it still showing (lines that overlap).
    let lo = 0, hi = cues.length - 1, at = -1;
    while (lo <= hi) { const mid = (lo + hi) >> 1; if (cues[mid][0] <= t) { at = mid; lo = mid + 1; } else hi = mid - 1; }
    const on = [];
    for (let k = at; k >= 0 && k > at - 8; k--) if (cues[k][1] > t) on.unshift(cues[k][2]);
    const text = on.join("\n");
    if (text !== cueText) cueText = text;
  }
  // Between the video's own time updates (four a second), lines change on time while it plays.
  $effect(() => {
    if (!playing || !cues?.length) return;
    let raf = 0;
    const step = () => { showCue(); raf = requestAnimationFrame(step); };
    raf = requestAnimationFrame(step);
    return () => cancelAnimationFrame(raf);
  });
  $effect(() => {
    captions;
    if (!captions) cueText = "";
    else showCue();
  });
  function quietTracks() {
    if (!video) return;
    for (const t of video.textTracks) if (t.mode !== "disabled") t.mode = "disabled";
  }
  $effect(() => {
    if (!video) return;
    quietTracks();
    video.textTracks.onaddtrack = quietTracks;
    video.textTracks.onchange = quietTracks;
  });

  // Films and episodes pick up where they were left, here or on the TV, and say how far they got.
  async function resume() {
    duration = video.duration;
    if (!video.videoWidth) { broken = true; return; }
    if (!library) return;
    try {
      const p = (await get("api/progress")).items?.find((x) => x.path === here.path);
      if (p?.resumeAt) {
        video.currentTime = p.resumeAt;
        toast(`Carrying on from ${clock(p.resumeAt)}${p.device === "tv" ? ", where the TV stopped" : ""}`);
      }
    } catch { /* from the beginning */ }
  }
  let sentAt = 0;
  function track(now = false) {
    if (!library || !video?.duration || !isFinite(video.duration)) return;
    if (!now && Date.now() - sentAt < 15000) return;
    sentAt = Date.now();
    post("api/progress", { path: here.path, position: video.currentTime, duration: video.duration, device: "phone" }).catch(() => {});
  }
  function tick() {
    if (!seeking) time = video.currentTime;
    // Chrome can show the picture of a film whose sound it can't decode, without saying so.
    if (!silent && video.currentTime > 3 && !video.muted && video.volume > 0 && "webkitAudioDecodedByteCount" in video && video.webkitAudioDecodedByteCount === 0) silent = true;
    track();
    showCue();
  }
  function progress() {
    const b = video.buffered;
    for (let k = 0; k < b.length; k++) if (b.start(k) <= video.currentTime + 1) buffered = b.end(k);
  }

  // Scrubbing frames (trickplay): the film's frames every few seconds on a few sheets, made once by the NAS, so the
  // frame under the finger shows at once while dragging the bar. Asked for as the film starts.
  let trick = $state(null);
  $effect(() => {
    const p = here.path;
    trick = null;
    let live = true, timer;
    const ask = () => get(`api/media/trickplay?path=${encodeURIComponent(p)}`).then((d) => {
      if (!live || !d) return;
      if (d.ready) trick = d.meta;
      else if (d.working) timer = setTimeout(ask, 60000);
    }).catch(() => {});
    ask();
    return () => { live = false; clearTimeout(timer); };
  });
  const trickTile = (t) => {
    if (!trick) return null;
    const n = Math.min(trick.count - 1, Math.floor(t / trick.interval)), per = trick.cols * trick.rows, i = n % per;
    return { url: `api/media/trickplay/sheet?n=${Math.floor(n / per) + 1}&path=${encodeURIComponent(here.path)}`, x: (i % trick.cols) * trick.w, y: Math.floor(i / trick.cols) * trick.h };
  };

  // Moving through it: the bar follows the finger, and the picture follows the bar.
  function seekAt(ev) {
    const r = bar.getBoundingClientRect();
    time = Math.min(1, Math.max(0, (ev.clientX - r.left) / r.width)) * (duration || 0);
    if (tvCtl) tvCtl.seek(time);
    else video.currentTime = time;
  }
  function scrubDown(ev) { seeking = true; bar.setPointerCapture?.(ev.pointerId); seekAt(ev); poke(); }
  const scrubMove = (ev) => { if (seeking) seekAt(ev); };
  const scrubUp = () => { seeking = false; poke(); };
  function scrubKey(ev) {
    if (ev.key === "ArrowLeft" || ev.key === "ArrowRight") { ev.preventDefault(); ev.stopPropagation(); skip(ev.key === "ArrowLeft" ? -10 : 10); }
  }

  // Holding the picture plays at double speed until let go; a swipe up brings the scenes, a swipe down puts them away.
  let holdTimer, downAt = null;
  function press(ev) {
    if (ev.target.closest("button, .scrub, .pl-subs, .pl-strip")) { downAt = null; return; }
    downAt = { x: ev.clientX, y: ev.clientY };
    clearTimeout(holdTimer);
    holdTimer = setTimeout(() => { if (downAt && playing) { holding = true; video.playbackRate = 2; } }, 450);
  }
  function drag(ev) {
    if (ev.pointerType === "mouse") poke();
    if (downAt && Math.hypot(ev.clientX - downAt.x, ev.clientY - downAt.y) > 14) clearTimeout(holdTimer);
  }
  function letGo() {
    clearTimeout(holdTimer);
    if (holding) { holding = false; video.playbackRate = 1; }
    downAt = null;
  }

  // The scenes: a picture every couple of minutes (more for short videos), made by the NAS as they come into view.
  const sceneCount = $derived(duration && isFinite(duration) ? Math.min(60, Math.max(Math.min(8, Math.floor(duration)), Math.round(duration / 120))) : 0);
  const scenes = $derived(Array.from({ length: sceneCount }, (_, k) => Math.floor(((k + 0.5) * duration) / sceneCount)));
  const sceneURL = (t) => `api/media/frame?path=${encodeURIComponent(here.path)}&t=${t}`;
  function openScenes() {
    if (!sceneCount) return;
    stripOpen = true;
    poke();
    requestAnimationFrame(() => {
      const k = Math.min(sceneCount - 1, Math.floor((time / duration) * sceneCount));
      strip?.children[k]?.scrollIntoView({ inline: "center", block: "nearest" });
    });
  }
  function goToScene(t) { video.currentTime = t; time = t; stripOpen = false; poke(); }

  // A tap shows or hides the controls; a quick second tap on either side skips.
  let lastTap = 0, tapTimer, hintTimer;
  function tap(ev) {
    const from = downAt;
    clearTimeout(holdTimer);
    if (holding) { letGo(); return; }
    downAt = null;
    if (ev.target.closest("button, .scrub, .pl-subs, .pl-strip")) return;
    if (from && ev.clientY - from.y < -60 && Math.abs(ev.clientX - from.x) < 90) { openScenes(); return; }
    if (from && ev.clientY - from.y > 60 && stripOpen) { stripOpen = false; poke(); return; }
    if (subsOpen) { subsOpen = false; return; }
    if (stripOpen) { stripOpen = false; poke(); return; }
    const now = performance.now();
    const r = shell.getBoundingClientRect();
    const x = (ev.clientX - r.left) / r.width;
    if (now - lastTap < 300 && (x < 0.35 || x > 0.65)) {
      clearTimeout(tapTimer);
      lastTap = now;
      const side = x < 0.5 ? -1 : 1;
      skip(side * 10);
      hint = { side, n: (hint?.side === side ? hint.n : 0) + 10 };
      clearTimeout(hintTimer);
      hintTimer = setTimeout(() => (hint = null), 700);
      return;
    }
    lastTap = now;
    clearTimeout(tapTimer);
    tapTimer = setTimeout(() => { if (shown && playing) { shown = false; clearTimeout(hideTimer); } else poke(); }, 260);
  }

  // Full screen turns a wide film sideways on a phone. The player itself goes full screen, so V-alt's subtitles and
  // controls come too (an iPad's Safari only has the older, prefixed way); only an iPhone, which can't, uses its own.
  const fsElement = () => document.fullscreenElement || document.webkitFullscreenElement;
  async function fullscreen() {
    try {
      if (fsElement()) { await (document.exitFullscreen || document.webkitExitFullscreen).call(document); return; }
      if (shell.requestFullscreen) {
        await shell.requestFullscreen({ navigationUI: "hide" });
        if (video.videoWidth > video.videoHeight) await screen.orientation?.lock?.("landscape").catch(() => {});
      } else if (shell.webkitRequestFullscreen) shell.webkitRequestFullscreen();
      else video.webkitEnterFullscreen?.();
    } catch { /* stays as it is */ }
    poke();
  }

  // Subtitles sized to the picture, not the screen: small on a phone held upright, larger in full screen.
  $effect(() => {
    if (!frame) return;
    // A base that suits the picture (by its height, or its width when held upright, where the picture is short), then
    // clearly smaller or larger by choice.
    const k = { s: 0.65, m: 0.8, l: 1 }[prefs.subSize] || 0.8;
    frame.style.setProperty("--cue-color", prefs.subColor === "yellow" ? "#ffd60a" : "#fff");
    const fit = () => {
      const base = Math.min(26, Math.max(14, frame.clientHeight * 0.05, frame.clientWidth * 0.038));
      frame.style.setProperty("--cue", `${Math.round(base * k)}px`);
    };
    const ro = new ResizeObserver(fit);
    ro.observe(frame);
    fit();
    return () => ro.disconnect();
  });

  onMount(() => {
    const changed = () => { full = !!fsElement(); if (!full) screen.orientation?.unlock?.(); };
    const key = (ev) => {
      if (document.querySelector(".scrim") || ev.target.closest?.("input, textarea")) return;
      if (ev.key === " " || ev.key === "k") { ev.preventDefault(); toggle(); }
      else if (ev.key === "ArrowLeft" || ev.key === "j") { ev.stopImmediatePropagation(); skip(-10); }
      else if (ev.key === "ArrowRight" || ev.key === "l") { ev.stopImmediatePropagation(); skip(10); }
      else if (ev.key === "f") fullscreen();
      else if (ev.key === "c" && subs.length) { captions = !captions; poke(); }
    };
    document.addEventListener("fullscreenchange", changed);
    document.addEventListener("webkitfullscreenchange", changed);
    document.addEventListener("keydown", key, true);
    return () => {
      track(true);
      tvCtl?.off();
      clearTimeout(hideTimer); clearTimeout(tapTimer); clearTimeout(hintTimer);
      document.removeEventListener("fullscreenchange", changed);
      document.removeEventListener("webkitfullscreenchange", changed);
      document.removeEventListener("keydown", key, true);
      if (fsElement()) (document.exitFullscreen || document.webkitExitFullscreen).call(document)?.catch?.(() => {});
    };
  });
</script>

<!-- svelte-ignore a11y_no_static_element_interactions, a11y_click_events_have_key_events -->
<div class="player" class:bare={!shown} class:scrubbing={seeking && !!trick} class:full bind:this={shell} onpointerdown={press} onpointerup={tap} onpointermove={drag} onpointercancel={letGo} oncontextmenu={(ev) => ev.preventDefault()}>
  <div class="pl-frame" bind:this={frame}>
  <!-- svelte-ignore a11y_media_has_caption -->
  <!-- disableremoteplayback: Chrome otherwise lays its own big cast button over every video. -->
  <video bind:this={video} disableremoteplayback src={fileURL(here)} poster={canThumb(entry.name) ? thumbURL(entry.path, entry.mtime, "l") : undefined} playsinline preload="metadata" autoplay
    onplay={() => { if (tvCtl) video.pause(); else playing = true; }} onpause={() => { playing = false; track(true); }} onended={() => { playing = false; track(true); }}
    onwaiting={() => (waiting = true)} onplaying={() => (waiting = false)} oncanplay={() => (waiting = false)}
    onloadedmetadata={resume} ondurationchange={() => (duration = video.duration)} ontimeupdate={tick} onprogress={progress} onerror={() => (broken = true)}>
  </video>
  {#if cueText}<div class="pl-cues"><span>{cueText}</span></div>
  {:else if captions && chosenSub && cues === null && shown}<div class="pl-cues pl-cues-wait"><span>Subtitles loading…</span></div>{/if}
  </div>
  {#if holding}<div class="pl-speed">2× <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 6v12l8-6zM12 6v12l8-6z" /></svg></div>{/if}

  {#if tv}
    <div class="pl-ontv" role="status"><Icon name="cast" /><b>Playing on {tv.device}</b><button onclick={() => tvCtl?.stop()}>Stop casting</button></div>
  {/if}
  {#if waiting && !broken && !tv}<div class="pl-spin" aria-label="Loading"></div>{/if}
  {#if hint}<div class="pl-hint" class:left={hint.side < 0}>{hint.side < 0 ? "−" : "+"}{hint.n} s</div>{/if}

  <div class="pl-top">
    <button class="pl-btn" aria-label="Close" onclick={onclose}><Icon name="close" /></button>
    <div class="pl-title"><b>{title}</b>{#if entry.detail}<small>{entry.detail}</small>{/if}</div>
    {#if tvHere}<button class="pl-btn" aria-label="Play on TV" disabled={sending} onclick={playOnTV}>{#if sending}<span class="subs-spin"></span>{:else}<Icon name="tv" />{/if}</button>{/if}
    {#if canCast}<button class="pl-btn" aria-label="Cast" onclick={castIt}><Icon name="cast" /></button>{/if}
    {#if subs.length}<button class="pl-btn pl-cc" class:on={captions} aria-label="Subtitles" aria-expanded={subsOpen} onclick={() => { subsOpen = !subsOpen; poke(); }}><span>CC</span></button>{/if}
    <button class="pl-btn pl-vlc" aria-label="Open in VLC" onclick={vlc}><Icon name="cone" /></button>
    {#if onmore}<button class="pl-btn" aria-label="More" onclick={onmore}><Icon name="more" /></button>{/if}
  </div>

  {#if !broken}
    <div class="pl-mid">
      <button class="pl-btn pl-jump" aria-label="Back 10 seconds" onclick={() => skip(-10)}>
        <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M12 5.5a7.5 7.5 0 1 1-7.5 7.5" /><path d="M12 5.5l2.4-2.4M12 5.5l2.4 2.4" /></svg><span>10</span>
      </button>
      <button class="pl-btn pl-play" aria-label={shownPlaying ? "Pause" : "Play"} onclick={toggle}>
        <svg viewBox="0 0 24 24" aria-hidden="true">{#if shownPlaying}<rect x="6.5" y="5" width="4" height="14" rx="1.2" /><rect x="13.5" y="5" width="4" height="14" rx="1.2" />{:else}<path d="M8 5.5v13l11-6.5z" />{/if}</svg>
      </button>
      <button class="pl-btn pl-jump" aria-label="Forward 10 seconds" onclick={() => skip(10)}>
        <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M12 5.5a7.5 7.5 0 1 0 7.5 7.5" /><path d="M12 5.5 9.6 3.1M12 5.5 9.6 7.9" /></svg><span>10</span>
      </button>
    </div>

    <div class="pl-bottom">
      <div class="scrub" class:active={seeking} bind:this={bar} role="slider" tabindex="0" aria-label="Position"
        aria-valuemin="0" aria-valuemax={Math.round(duration || 0)} aria-valuenow={Math.round(time)} aria-valuetext={clock(time)}
        onpointerdown={scrubDown} onpointermove={scrubMove} onpointerup={scrubUp} onpointercancel={scrubUp} onkeydown={scrubKey}>
        <i class="scrub-buf" style:width="{pct(buffered)}%"></i>
        <i class="scrub-done" style:width="{pct(time)}%"></i>
        <i class="scrub-knob" style:left="{pct(time)}%"></i>
        {#if seeking && trick}
          {@const tile = trickTile(time)}
          <span class="scrub-preview" style:left="clamp(118px, {pct(time)}%, calc(100% - 118px))">
            <span class="scrub-frame" style:background-image={`url("${tile.url}")`} style:background-position="-{tile.x * (224 / trick.w)}px -{tile.y * (224 / trick.w)}px"
              style:background-size="{trick.cols * 224}px {trick.rows * trick.h * (224 / trick.w)}px"></span>
            <span class="scrub-time">{clock(time)}</span>
          </span>
        {/if}
      </div>
      <div class="pl-times">
        <span>{clock(time)}</span>
        <span class="pl-left">−{clock((duration || 0) - time)}</span>
        <button class="pl-btn pl-small" aria-label="Scenes" aria-expanded={stripOpen} onclick={() => (stripOpen ? (stripOpen = false) : openScenes())}><Icon name="grid" /></button>
        <button class="pl-btn pl-small" aria-label={full ? "Leave full screen" : "Full screen"} onclick={fullscreen}>
          <svg viewBox="0 0 24 24" aria-hidden="true">{#if full}<path d="M9 4v5H4M15 4v5h5M9 20v-5H4M15 20v-5h5" />{:else}<path d="M4 9V4h5M20 9V4h-5M4 15v5h5M20 15v5h-5" />{/if}</svg>
        </button>
      </div>
    </div>
  {/if}

  {#if stripOpen && sceneCount}
    <div class="pl-strip" bind:this={strip} aria-label="Scenes">
      {#each scenes as t, k (k)}
        <button class="pl-scene" class:now={Math.min(sceneCount - 1, Math.floor((time / duration) * sceneCount)) === k} onclick={() => goToScene(t)}>
          <img src={sceneURL(t)} alt="" loading="lazy" onerror={(ev) => ev.target.remove()} /><span>{clock(t)}</span>
        </button>
      {/each}
    </div>
  {/if}

  {#if subsOpen}
    <div class="pl-subs" role="dialog" aria-label="Subtitles">
      <div class="pl-row"><span>Subtitles</span>
        <div class="pl-seg"><button aria-pressed={captions} onclick={() => (captions = true)}>On</button><button aria-pressed={!captions} onclick={() => (captions = false)}>Off</button></div>
      </div>
      {#if choices.length > 1}
        <div class="pl-row pl-langs"><span>Language</span>
          <div class="pl-seg pl-scroll">{#each choices as x (subKey(x))}<button aria-pressed={chosenSub === x} onclick={() => { picked = subKey(x); captions = true; }}>{x.label || x.lang}</button>{/each}</div>
        </div>
      {/if}
      <div class="pl-row"><span>Size</span>
        <div class="pl-seg">{#each [["s", "Small"], ["m", "Medium"], ["l", "Large"]] as [id, name] (id)}<button aria-pressed={prefs.subSize === id} onclick={() => setPref("subSize", id)}>{name}</button>{/each}</div>
      </div>
      <div class="pl-row"><span>Colour</span>
        <div class="pl-seg">{#each [["white", "White"], ["yellow", "Yellow"]] as [id, name] (id)}<button class="pl-swatch {id}" aria-pressed={prefs.subColor === id} onclick={() => setPref("subColor", id)}><i></i>{name}</button>{/each}</div>
      </div>
    </div>
  {/if}

  {#if prep}
    <div class="pl-subs pl-prep" role="dialog" aria-label="Get it ready for the TV">
      <b>{prep.state === "done" ? "Ready for the TV" : "Get it ready for the TV"}</b>
      {#if prep.state === "working"}
        <p>Repackaging on the NAS. You can keep watching; it takes a few minutes.</p>
        <div class="pl-prep-bar" role="progressbar" aria-valuemin="0" aria-valuemax="100" aria-valuenow={Math.round(prep.done * 100)}><i style:width="{Math.max(3, prep.done * 100)}%"></i></div>
        <small>{Math.round(prep.done * 100)}%</small>
      {:else if prep.state === "done"}
        <p>It now plays on older Chromecast devices too.</p>
        <div class="pl-prep-actions"><button class="pl-prep-alt" onclick={() => (prep = null)}>Later</button><button onclick={() => { prep = null; castIt(); }}>Cast now</button></div>
      {:else if prep.state === "failed"}
        <p>{prep.error}</p>
        <div class="pl-prep-actions"><button class="pl-prep-alt" onclick={() => (prep = null)}>Close</button><button onclick={vlc}>Open in VLC</button></div>
      {:else}
        <p>This TV can't play the film as it is. The NAS can repackage it into an MP4 with the same picture, in a few minutes, and it then plays on any Chromecast.</p>
        {#each prep.changes as c (c)}<p class="pl-prep-note">{c}</p>{/each}
        <div class="pl-prep-actions"><button class="pl-prep-alt" onclick={() => (prep = null)}>Not now</button><button onclick={prepare}>Prepare</button></div>
      {/if}
    </div>
  {/if}

  {#if broken || silent}
    <div class="pl-note">
      <span>{broken ? "This video doesn't play in the browser." : "No sound? The browser can't play this film's audio."}</span>
      <button onclick={vlc}>Open in VLC</button>
    </div>
  {/if}
</div>
