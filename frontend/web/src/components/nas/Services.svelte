<script>
  // The owner's Services panel: how V-alt is reached from outside the home (Tailscale). Media's services (film details,
  // subtitles, Downloads) are in Media settings.
  import Skeleton from "../common/Skeleton.svelte";
  import Icon from "../common/Icon.svelte";
  import Empty from "../common/Empty.svelte";
  import { get } from "../../helpers/state.svelte.js";
  import { goBack, navigate } from "../../helpers/state.svelte.js";

  let s = $state(null);
  let problem = $state(null);
  get("api/settings").then((d) => (s = d)).catch((err) => (problem = err.message || "Can't reach the NAS."));
  const daysLeft = (iso) => (iso ? Math.round((Date.parse(iso) - Date.now()) / 86400000) : null);
</script>

<header class="top">
  <button class="square" aria-label="Back" onclick={goBack}><Icon name="back" /></button>
  <div class="top-title"><h1>Services</h1><span class="readout">What V-alt connects to</span></div>
</header>

{#if problem && !s}
  <Empty glyph="info" title="Services aren't available" text={problem} />
{:else if s}
  <div class="cards services">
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
      <h2>Media</h2>
      <p class="sub">Film details, subtitles, Downloads and conversions.</p>
      <div class="svc-links"><button class="btn-soft" onclick={() => navigate("#/mediasettings")}>Media settings</button></div>
    </section>
  </div>
{:else}
  <Skeleton kind="rows" />
{/if}
