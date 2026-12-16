<script>
  // Private: files behind a PIN. They show nowhere else in V-alt (Files, Search, Photos, Media, previews), and this
  // page shows them only after the PIN. The key the PIN gives lives here only, never stored: leaving the page, or
  // V-alt going to the background, locks it again; so does the NAS after 10 idle minutes. Nothing here is cached.
  import { onDestroy } from "svelte";
  import { fade, scale } from "svelte/transition";
  import { cubicOut } from "svelte/easing";
  import Icon from "../common/Icon.svelte";
  import Empty from "../common/Empty.svelte";
  import { bytes, changed, failed, get, post, q, toast, when } from "../../helpers/state.svelte.js";
  import { askConfirm } from "../../helpers/state.svelte.js";
  import { navigate, openLayer } from "../../helpers/state.svelte.js";

  const GLYPHS = { dir: "folder", audio: "audio", video: "video", image: "image", pdf: "pdf" };
  let key = null;
  let info = $state(null); // { pin, open, entries }
  let path = $state("");
  let error = $state(null);
  let viewing = $state(null);

  // The PIN pad: unlock, or set (new, then again), or change (current, new, again).
  let pad = $state({ mode: "unlock", step: 0, first: "", old: "" });
  let digits = $state("");
  let padError = $state("");
  let shake = $state(0);
  let busy = $state(false);

  // Every call carries the key that opened Private, while it's open.
  const call = (url, body) => {
    const opts = { headers: key ? { "X-Private": key } : {} };
    return body === undefined ? get(url, opts) : post(url, body, opts);
  };

  async function refresh() {
    try {
      const d = await call(`api/private?path=${q(path)}`);
      if (key && !d.open) { key = null; if (info?.open) toast("Private locked"); }
      info = d;
      error = null;
      if (!d.pin) pad = { mode: "set", step: 0, first: "", old: "" };
    } catch (err) { error = err; }
  }
  refresh();

  const prompt = $derived(pad.mode === "unlock" ? "Enter PIN"
    : pad.mode === "set" ? (pad.step === 0 ? "Choose a PIN" : "Enter it again")
    : pad.step === 0 ? "Current PIN" : pad.step === 1 ? "New PIN" : "Enter it again");

  function press(d) {
    padError = "";
    if (d === "del") digits = digits.slice(0, -1);
    else if (d === "ok") submit();
    else if (digits.length < 8) digits += d;
  }

  function wrong(msg) {
    padError = msg;
    digits = "";
    shake++;
  }

  async function submit() {
    if (busy) return;
    if (digits.length < 4) return wrong("At least 4 digits");
    const pin = digits;
    const isNew = (pad.mode === "set" && pad.step === 0) || (pad.mode === "change" && pad.step === 1);
    if (isNew) { pad = { ...pad, step: pad.step + 1, first: pin }; digits = ""; return; }
    if (pad.mode === "change" && pad.step === 0) { pad = { ...pad, step: 1, old: pin }; digits = ""; return; }
    if (pad.mode !== "unlock" && pin !== pad.first) { pad = { ...pad, step: pad.mode === "set" ? 0 : 1, first: "" }; return wrong("They didn't match"); }
    busy = true;
    try {
      const res = pad.mode === "unlock" ? await call("api/private/unlock", { pin }) : await call("api/private/pin", { pin, old: pad.old });
      key = res.key;
      if (pad.mode === "set") toast("PIN set");
      if (pad.mode === "change") toast("PIN changed");
      pad = { mode: "unlock", step: 0, first: "", old: "" };
      digits = "";
      await refresh();
    } catch (err) {
      if (pad.mode === "change") pad = { ...pad, step: 0, old: "", first: "" };
      wrong(err.message);
    } finally { busy = false; }
  }

  function onKey(ev) {
    if (info?.open || viewing || !info) return;
    if (/^[0-9]$/.test(ev.key)) press(ev.key);
    else if (ev.key === "Backspace") press("del");
    else if (ev.key === "Enter") press("ok");
    else return;
    ev.preventDefault();
  }

  function lock() {
    if (!key) return;
    const k = key;
    key = null;
    post("api/private/lock", {}, { headers: { "X-Private": k }, keepalive: true }).catch(() => {});
    viewing = null;
    path = "";
    if (info) info = { pin: info.pin, open: false };
  }
  const onHide = () => { if (document.hidden) lock(); };
  document.addEventListener("visibilitychange", onHide);
  window.addEventListener("keydown", onKey);
  onDestroy(() => {
    document.removeEventListener("visibilitychange", onHide);
    window.removeEventListener("keydown", onKey);
    lock();
  });

  const fileURL = (e, dl) => `api/private/file?path=${q(e.path)}&k=${key}${dl ? "&dl=1" : ""}`;
  const parent = (p) => (p.includes("/") ? p.slice(0, p.lastIndexOf("/")) : "");

  function open(e) {
    if (e.dir) { path = e.path; info = { ...info, entries: null }; refresh(); return; }
    if (e.kind === "image" || e.kind === "video" || e.kind === "audio") {
      // A history step of its own, so Back closes it rather than leaving (and locking) Private.
      history.pushState({ ...history.state }, "", location.hash);
      viewing = e;
      return;
    }
    save(e);
  }
  const closeViewer = () => { if (viewing) history.back(); };
  function onPop() { if (viewing) viewing = null; }
  window.addEventListener("popstate", onPop);
  onDestroy(() => window.removeEventListener("popstate", onPop));

  function save(e) {
    const a = document.createElement("a");
    a.href = fileURL(e, true);
    a.rel = "noreferrer";
    document.body.append(a);
    a.click();
    a.remove();
  }

  async function out(entries, body) {
    try {
      const res = await call("api/private/out", { paths: entries.map((e) => e.path), ...body });
      changed();
      await refresh();
      return res;
    } catch (err) {
      if (err.status === 401) { key = null; await refresh(); }
      throw err;
    }
  }

  function menu(e) {
    const items = [];
    if (!e.dir) items.push({ icon: "download", label: "Download", run: () => save(e) });
    items.push({ icon: "move", label: "Move to Files", next: () => openLayer("picker", {
      entries: [e], mode: "move",
      onPick: async (dest) => { const r = await out([e], { dest }); toast(r.done ? `Moved to ${dest ? dest.slice(dest.lastIndexOf("/") + 1) : "Files"}` : "Couldn't move it"); },
    }) });
    items.push({ icon: "trash", label: "Delete for good", danger: true, next: () => askConfirm({
      title: "Delete for good?", text: `"${e.name}" can't be recovered. It doesn't go to Trash.`, action: "Delete",
      run: async () => { await out([e], { delete: true }); },
    }) });
    openLayer("sheet", { title: e.name, items });
  }

  function pageMenu() {
    openLayer("sheet", { title: "Private", items: [
      { icon: "lock", label: "Lock", run: lock },
      { icon: "rename", label: "Change PIN", run: () => { lock(); pad = { mode: "change", step: 0, first: "", old: "" }; } },
    ] });
  }

  function back() {
    if (info?.open && path) { path = parent(path); refresh(); }
    else navigate("#/files/");
  }
</script>

<header class="top">
  <button class="square" aria-label="Back" onclick={back}><Icon name="back" /></button>
  <div class="top-title">
    <h1>{info?.open && path ? path.slice(path.lastIndexOf("/") + 1) : "Private"}</h1>
    <span class="readout">{#if info?.open && info.entries}{info.entries.length} {info.entries.length === 1 ? "item" : "items"}{:else if info?.pin}Locked{/if}</span>
  </div>
  {#if info?.open}
    <button class="square" aria-label="Lock" onclick={lock}><Icon name="lock" /></button>
    <button class="square" aria-label="Private options" onclick={pageMenu}><Icon name="more" /></button>
  {/if}
</header>

{#if error}
  <Empty glyph="info" title="Can't load this" text={error.message}><button class="pill" onclick={refresh}>Try again</button></Empty>
{:else if info && !info.open}
  <div class="pv-pad" in:fade={{ duration: 180 }}>
    <span class="pv-glyph"><Icon name="lock" /></span>
    <p class="pv-prompt">{prompt}</p>
    {#key shake}
      <div class="pv-dots" class:shake={shake > 0} aria-live="polite" aria-label="{digits.length} digits entered">
        {#each { length: Math.max(4, digits.length) } as _, i}<span class:on={i < digits.length}></span>{/each}
      </div>
    {/key}
    <p class="pv-error">{padError || (pad.mode === "set" && pad.step === 0 ? "4 to 8 digits" : "")}</p>
    <div class="pv-keys">
      {#each ["1", "2", "3", "4", "5", "6", "7", "8", "9", "del", "0", "ok"] as d (d)}
        <button class="pv-key" class:pv-act={d === "del" || d === "ok"} disabled={busy} aria-label={d === "del" ? "Delete digit" : d === "ok" ? "Done" : d} onclick={() => press(d)}>
          {#if d === "del"}<Icon name="back" />{:else if d === "ok"}<Icon name="check" />{:else}{d}{/if}
        </button>
      {/each}
    </div>
    {#if pad.mode === "change"}<button class="text-btn" onclick={() => { pad = { mode: "unlock", step: 0, first: "", old: "" }; digits = ""; padError = ""; }}>Cancel</button>{/if}
  </div>
{:else if info?.open && info.entries && !info.entries.length}
  <Empty glyph="lock" title="Nothing private yet" text="In Files, open an item's menu and choose Make private." />
{:else if info?.open && info.entries}
  {#each info.entries as e (e.path)}
    <div class="row" style:height="64px">
      <button class="row-open" onclick={() => open(e)}>
        <span class="row-thumb"><Icon name={GLYPHS[e.kind] || "file"} /></span>
        <span class="row-text">
          <span class="row-name">{e.name}</span>
          <span class="row-meta">{e.dir ? "Folder" : bytes(e.size)} · {when(e.mtime)}</span>
        </span>
      </button>
      <button class="more" aria-label="Options for {e.name}" onclick={() => menu(e)}><Icon name="more" /></button>
    </div>
  {/each}
{/if}

{#if viewing}
  <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
  <div class="pv-view" transition:fade={{ duration: 160 }} onclick={(ev) => { if (ev.target === ev.currentTarget) closeViewer(); }}>
    <button class="square pv-close" aria-label="Close" onclick={closeViewer}><Icon name="close" /></button>
    <div class="pv-media" in:scale={{ start: 0.96, duration: 220, easing: cubicOut }}>
      {#if viewing.kind === "image"}<img src={fileURL(viewing)} alt={viewing.name} referrerpolicy="no-referrer" />
      {:else if viewing.kind === "video"}<!-- svelte-ignore a11y_media_has_caption --><video src={fileURL(viewing)} controls autoplay playsinline></video>
      {:else}<audio src={fileURL(viewing)} controls autoplay></audio>{/if}
    </div>
    <p class="pv-name">{viewing.name}</p>
  </div>
{/if}

<style>
  .pv-pad { display: flex; flex-direction: column; align-items: center; gap: 14px; padding: 28px var(--gutter) calc(28px + var(--safe-bottom)); }
  .pv-glyph { display: grid; place-items: center; width: 56px; height: 56px; border-radius: 50%; background: var(--fill); color: var(--accent); }
  .pv-glyph :global(svg) { width: 26px; height: 26px; }
  .pv-prompt { margin: 4px 0 0; font-size: 17px; font-weight: 600; color: var(--text); }
  .pv-dots { display: flex; gap: 14px; height: 14px; }
  .pv-dots span { width: 12px; height: 12px; border-radius: 50%; border: 1.5px solid var(--line-strong); transition: background .15s, border-color .15s, transform .15s var(--spring); }
  .pv-dots span.on { background: var(--accent); border-color: var(--accent); transform: scale(1.1); }
  .pv-dots.shake { animation: pvshake .36s var(--ease); }
  @keyframes pvshake { 20%, 60% { transform: translateX(-8px); } 40%, 80% { transform: translateX(8px); } }
  .pv-error { min-height: 18px; margin: 0; font-size: 13px; color: var(--dim); }
  .pv-keys { display: grid; grid-template-columns: repeat(3, 72px); gap: 14px 22px; margin-top: 6px; }
  .pv-key { width: 72px; height: 72px; border-radius: 50%; border: 0; background: var(--fill); color: var(--text); font: 500 26px var(--sans); display: grid; place-items: center; transition: background .12s, transform .12s; }
  .pv-key:active { background: var(--fill-2); transform: scale(.94); }
  .pv-key.pv-act { background: transparent; color: var(--dim); }
  .pv-key :global(svg) { width: 24px; height: 24px; }
  .pv-view { position: fixed; inset: 0; z-index: 90; display: flex; flex-direction: column; align-items: center; justify-content: center; gap: 12px; background: #000; padding: var(--safe-top) 0 var(--safe-bottom); }
  .pv-close { position: absolute; top: calc(10px + var(--safe-top)); right: 12px; color: #fff; }
  .pv-media { display: grid; place-items: center; width: 100%; max-height: 86vh; }
  .pv-media img, .pv-media video { max-width: 100%; max-height: 86vh; object-fit: contain; }
  .pv-media audio { width: min(90vw, 480px); }
  .pv-name { margin: 0; max-width: 90vw; font-size: 13px; color: rgba(255, 255, 255, .7); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
</style>
