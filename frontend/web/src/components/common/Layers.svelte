<script>
  import { tick } from "svelte";
  import Icon from "./Icon.svelte";
  import Viewer from "../files/Viewer.svelte";
  import Picker from "../files/Picker.svelte";
  import InfoSheet from "../files/InfoSheet.svelte";
  import SiteForm from "../media/SiteForm.svelte";
  import NetDriveForm from "../nas/NetDriveForm.svelte";
  import VersionsSheet from "../nas/VersionsSheet.svelte";
  import TitlePage from "../media/TitlePage.svelte";
  import MediaPage from "../media/MediaPage.svelte";
  import DiscoverPage from "../media/DiscoverPage.svelte";
  import ShareSheet from "../shared/ShareSheet.svelte";
  import { failed } from "../../helpers/data.svelte.js";
  import { closeLayer, layers } from "../../helpers/router.svelte.js";

  let nameValue = $state("");
  let busy = $state(false);
  let nameInput = $state();
  let panel = $state();

  const top = $derived(layers[layers.length - 1]);
  const dialog = $derived(top && !["viewer", "select", "picker", "info", "share", "siteform", "netdrive", "versions", "title", "media", "discover"].includes(top.kind) ? top : null);
  const siteLayer = $derived(top?.kind === "siteform" ? top : null);
  const netLayer = $derived(top?.kind === "netdrive" ? top : null);
  const versionsLayer = $derived(top?.kind === "versions" ? top : null);
  const infoLayer = $derived(top?.kind === "info" ? top : null);
  const shareLayer = $derived(top?.kind === "share" ? top : null);
  const picker = $derived(top?.kind === "picker" ? top : null);
  const viewer = $derived(layers.find((l) => l.kind === "viewer"));
  const pages = $derived(layers.filter((l) => l.kind === "title" || l.kind === "media" || l.kind === "discover"));

  let shown = null;
  $effect(() => {
    const d = dialog;
    if (d === shown) return;
    shown = d;
    if (!d) return;
    if (d.kind === "name") nameValue = d.props.initial;
    tick().then(() => {
      if (d.kind === "name" && nameInput) {
        nameInput.focus();
        const dot = d.props.initial.lastIndexOf(".");
        nameInput.setSelectionRange(0, dot > 0 ? dot : d.props.initial.length);
      } else panel?.querySelector("button")?.focus();
    });
  });

  async function choose(item) {
    if (item.next) return item.next();
    if (dialog.props.keepOpen) return item.run();
    await closeLayer();
    try { await item.run(); } catch (err) { failed(err); }
  }
  async function submitName() {
    const v = nameValue.trim();
    if (!v || busy) return;
    busy = true;
    try { await dialog.props.submit(v); await closeLayer(); } catch (err) { failed(err); }
    busy = false;
  }
  async function confirm() {
    const run = dialog.props.run;
    await closeLayer();
    try { await run(); } catch (err) { failed(err); }
  }
  function onKey(ev) { if (ev.key === "Escape" && layers.length) closeLayer(); }
</script>

<svelte:window onkeydown={onKey} />

{#if viewer}
  {#key viewer.id}<Viewer items={viewer.props.items} index={viewer.props.index} flying={viewer.props.flying} />{/key}
{/if}

{#if picker}
  {#key picker.id}<Picker entries={picker.props.entries} mode={picker.props.mode} then={picker.props.then} onPick={picker.props.onPick} />{/key}
{/if}

{#if siteLayer}
  {#key siteLayer.id}<SiteForm site={siteLayer.props.site} done={siteLayer.props.done} />{/key}
{/if}

{#if versionsLayer}
  {#key versionsLayer.id}<VersionsSheet entry={versionsLayer.props.entry} />{/key}
{/if}

{#if netLayer}
  {#key netLayer.id}<NetDriveForm suggest={netLayer.props.suggest} done={netLayer.props.done} backup={netLayer.props.backup} />{/key}
{/if}

{#if shareLayer}
  {#key shareLayer.id}<ShareSheet entry={shareLayer.props.entry} />{/key}
{/if}

{#if infoLayer}
  {#key infoLayer.id}<InfoSheet entry={infoLayer.props.entry} />{/key}
{/if}

<!-- Title pages in the order they were opened, so the newest is on top: a search's versions over a Discover page,
     another title from "More like this" over the one it came from. -->
{#each pages as l (l.id)}
  {#if l.kind === "title"}<TitlePage {...l.props} />{:else if l.kind === "media"}<MediaPage {...l.props} />{:else}<DiscoverPage {...l.props} />{/if}
{/each}

{#if dialog}
  <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
  <div class="scrim layer-scrim" onclick={(ev) => { if (ev.target === ev.currentTarget) closeLayer(); }}>
    {#if dialog.kind === "sheet"}
      <div class="sheet" bind:this={panel} role="dialog" aria-modal="true" aria-label={dialog.props.title}>
        <div class="sheet-title">{dialog.props.title}</div>
        {#each dialog.props.items as item (item.label)}
          {#if item.toggle}
            <!-- A setting: switched in place, the sheet staying open -->
            <label class="sheet-btn nd-switch-row"><Icon name={item.icon} /><span class="bp-name"><span>{item.label}</span>{#if item.note}<small>{item.note}</small>{/if}</span><input type="checkbox" role="switch" class="switch" checked={item.on} onchange={(ev) => item.toggle(ev.currentTarget.checked)} /></label>
          {:else}
            <button class="sheet-btn" class:danger={item.danger} onclick={() => choose(item)}><Icon name={item.icon} />{item.label}</button>
          {/if}
        {/each}
      </div>
    {:else if dialog.kind === "name"}
      <div class="sheet dialog" role="dialog" aria-modal="true" aria-label={dialog.props.title}>
        <h3>{dialog.props.title}</h3>
        <input bind:this={nameInput} bind:value={nameValue} type="text" aria-label={dialog.props.title} autocomplete="off" maxlength="255"
          onkeydown={(ev) => { if (ev.key === "Enter") submitName(); }} />
        <div class="dialog-actions">
          <button class="pill" onclick={() => closeLayer()}>Cancel</button>
          <button class="pill primary" disabled={busy} onclick={submitName}>{dialog.props.action}</button>
        </div>
      </div>
    {:else}
      <div class="sheet dialog" bind:this={panel} role="alertdialog" aria-modal="true" aria-label={dialog.props.title}>
        <h3>{dialog.props.title}</h3>
        <p>{dialog.props.text}</p>
        <div class="dialog-actions">
          <button class="pill" onclick={() => closeLayer()}>Cancel</button>
          <button class="pill danger" onclick={confirm}>{dialog.props.action}</button>
        </div>
      </div>
    {/if}
  </div>
{/if}
