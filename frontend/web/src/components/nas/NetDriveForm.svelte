<script>
  // Connecting a network drive, in steps: signing in to what shares it, picking the drive and what it's for, the
  // NAS connecting (a minute at most), and what came of it. The NAS does the work, so each step waits on it.
  import Icon from "../common/Icon.svelte";
  import { bytes, get } from "../../helpers/state.svelte.js";
  import { closeLayer } from "../../helpers/state.svelte.js";
  import { askNetDrives } from "../../helpers/state.svelte.js";

  let { suggest = "", done, backup: canBackup = true } = $props();
  // svelte-ignore state_referenced_locally
  let host = $state(suggest), user = $state(""), password = $state("");
  let step = $state("sign-in"); // sign-in, set-up, connecting, done
  let shares = $state([]), share = $state(""), name = $state("");
  // svelte-ignore state_referenced_locally
  let use = $state(canBackup ? "backup" : "storage");
  let busy = $state(false);
  let problem = $state("");
  let drive = $state(null); // the drive as connected, for the last step
  let named = false; // the name was typed, so a change of use keeps it

  // A name for the drive: its share's, unless that's the router's own word for it.
  const title = (s) => s.replace(/[_-]+/g, " ").replace(/\b\w/g, (c) => c.toUpperCase());
  const suggestName = () => (use === "backup" ? "Backup" : /^(samba|share|public|usb|disk)/i.test(share) ? "Router drive" : title(share));
  $effect(() => { use; share; if (!named) name = suggestName(); });

  async function look(ev) {
    ev?.preventDefault();
    busy = true;
    problem = "";
    try {
      const res = await askNetDrives({ action: "look", host, user, password });
      if (!res.ok) { problem = res.error; return; }
      shares = res.shares;
      share = shares[0];
      step = "set-up";
    } catch (err) { problem = err.message || "That didn't work."; } finally { busy = false; }
  }

  async function connect(ev) {
    ev?.preventDefault();
    problem = "";
    step = "connecting";
    try {
      const res = await askNetDrives({ action: "add", host, share, user, password, name: name.trim(), backup: use === "backup" });
      if (!res.ok) { problem = res.error; step = "set-up"; return; }
      const d = await get("api/netdrives").catch(() => null);
      drive = d?.drives?.find((x) => x.id === res.drive) || { name: name.trim(), backup: use === "backup" };
      step = "done";
      done?.();
    } catch (err) { problem = err.message || "That didn't work."; step = "set-up"; }
  }

  const close = () => { if (step !== "connecting") closeLayer(); };
</script>

<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
<div class="scrim dash-scrim" onclick={(ev) => { if (ev.target === ev.currentTarget) close(); }}>
  <div class="dash-sheet nf" role="dialog" aria-modal="true" aria-label="Connect a network drive">
    <div class="nf-bar">
      {#if step === "set-up"}<button class="round" aria-label="Back" onclick={() => { step = "sign-in"; problem = ""; }}><Icon name="back" /></button>{:else}<span></span>{/if}
      {#if step !== "connecting"}<button class="round" aria-label="Close" onclick={close}><Icon name="close" /></button>{/if}
    </div>

    {#if step === "sign-in"}
      <form class="nf-step" onsubmit={look}>
        <span class="nd-icon nf-icon"><Icon name="drive" /></span>
        <h3>Connect a network drive</h3>
        <p class="nf-lede">A drive plugged into your router, or a folder a computer at home shares. Sign in with the name and password set in its sharing settings.</p>
        <div class="nd-group nf-fields">
          <label class="nf-field"><span>Address</span><input bind:value={host} autocomplete="off" autocapitalize="off" spellcheck="false" inputmode="url" placeholder="192.168.1.1" /></label>
          <label class="nf-field"><span>Username</span><input bind:value={user} autocomplete="off" autocapitalize="off" spellcheck="false" placeholder="Optional" /></label>
          <label class="nf-field"><span>Password</span><input type="password" bind:value={password} autocomplete="new-password" placeholder="Optional" /></label>
        </div>
        {#if problem}<p class="nd-note" role="alert">{problem}</p>{/if}
        <button class="nf-primary" type="submit" disabled={busy || !host.trim()}>{#if busy}<span class="subs-spin"></span>Looking for drives…{:else}Continue{/if}</button>
      </form>

    {:else if step === "set-up"}
      <form class="nf-step" onsubmit={connect}>
        <h3>Set it up</h3>
        {#if shares.length > 1}
          <p class="nf-label">Drive</p>
          <div class="nd-group" role="radiogroup" aria-label="Drive">
            {#each shares as x (x)}
              <button type="button" class="sheet-btn" role="radio" aria-checked={share === x} onclick={() => (share = x)}><Icon name="drive" /><span class="grow-name">{x}</span>{#if share === x}<span class="nf-tick"><Icon name="check" /></span>{/if}</button>
            {/each}
          </div>
        {:else}
          <p class="nf-lede">Found <b>{share}</b> at {host}.</p>
        {/if}
        <p class="nf-label">Use it for</p>
        <div class="nf-uses" role="radiogroup" aria-label="Use it for">
          <button type="button" class="nf-use" role="radio" aria-checked={use === "backup"} disabled={!canBackup} onclick={() => (use = "backup")}>
            <span class="nf-use-icon"><Icon name="copy" /></span>
            <b>Backup</b>
            <span>{canBackup ? "Everything on the NAS is copied onto it every night. Kept out of Files." : "You have a backup drive already."}</span>
            {#if use === "backup"}<span class="nf-tick"><Icon name="check" /></span>{/if}
          </button>
          <button type="button" class="nf-use" role="radio" aria-checked={use === "storage"} onclick={() => (use = "storage")}>
            <span class="nf-use-icon"><Icon name="folder" /></span>
            <b>More storage</b>
            <span>Shows up in Files as a folder, for anything you like.</span>
            {#if use === "storage"}<span class="nf-tick"><Icon name="check" /></span>{/if}
          </button>
        </div>
        <div class="nd-group nf-fields">
          <label class="nf-field"><span>Name</span><input bind:value={name} oninput={() => (named = true)} autocomplete="off" spellcheck="false" maxlength="60" /></label>
        </div>
        <p class="nf-hint">{use === "backup" ? "The first copy starts as soon as it's connected. Films and series aren't copied." : `It appears in Files as “${name.trim() || "…"}”.`}</p>
        {#if problem}<p class="nd-note" role="alert">{problem}</p>{/if}
        <button class="nf-primary" type="submit" disabled={!name.trim() || !share}>Connect</button>
      </form>

    {:else if step === "connecting"}
      <div class="nf-step nf-center" role="status">
        <span class="nf-ring"></span>
        <h3>Connecting {name.trim()}</h3>
        <p class="nf-lede">The NAS is connecting, checking the drive takes files, and measuring how fast it is. This takes up to a minute.</p>
      </div>

    {:else}
      <div class="nf-step nf-center">
        <span class="nf-done"><Icon name="check" /></span>
        <h3>{drive.backup ? "Backup is set up" : `${drive.name} is ready`}</h3>
        <p class="nf-lede">{drive.backup ? "The first copy has started. After that, the NAS copies what's changed every night." : "It's in Files now, as a folder of its own."}</p>
        {#if drive.size}
          <div class="nd-group nf-fields nf-summary">
            <dl class="nd-rows">
              <dt>Free</dt><dd>{bytes(drive.free)} of {bytes(drive.size)}</dd>
              {#if drive.readMB}<dt>Speed</dt><dd>{drive.readMB} MB/s read · {drive.writeMB} MB/s write</dd>{/if}
            </dl>
          </div>
        {/if}
        <button class="nf-primary" onclick={() => closeLayer()}>Done</button>
      </div>
    {/if}
  </div>
</div>
