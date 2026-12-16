<script>
  // Settings: the one place for everything you can set, reached by the same gear at the top of every tab. Plain words
  // and a line on what each holds, so someone who isn't into tech finds Media settings or lending without hunting.
  // Rows open the pages that already do the work; this phone's lending sits right here. The owner sees the NAS's
  // own pages too; someone let in sees only what's theirs.
  import Icon from "../common/Icon.svelte";
  import ThisPhone from "../common/ThisPhone.svelte";
  import Credits from "../common/Credits.svelte";
  import { goBack, ui } from "../../helpers/state.svelte.js";

  const owner = $derived(ui.me?.role === "owner");
  const groups = $derived([
    ["You", [
      ["#/private", "lock", "Private folder", "Locked with a PIN"],
      owner && ["#/notifications", "bell", "Notifications", "What the NAS tells you"],
    ]],
    owner && ["Films & series", [
      ["#/mediasettings", "video", "Media settings", "Downloads, sites and conversions"],
    ]],
    owner && ["NAS", [
      ["#/nas", "drive", "Storage & health", "Space, temperature and updates"],
      ["#/people", "users", "People", "Who can use the NAS"],
      ["#/backup", "copy", "Backup", "A second copy of everything"],
      ["#/services", "link", "Remote access", "Reach the NAS away from home"],
    ]],
  ].filter(Boolean).map(([t, rows]) => [t, rows.filter(Boolean)]));
  // Each row's tile in its own colour, as in the phone's own settings.
  const HUES = { lock: 265, bell: 0, video: 225, drive: 150, users: 200, copy: 30, link: 190, globe: 190 };
</script>

<header class="top">
  <button class="square" aria-label="Back" onclick={goBack}><Icon name="back" /></button>
  <div class="top-title"><h1>Settings</h1><span class="readout">{owner ? "Your NAS and this phone" : ui.me?.name || "This phone"}</span></div>
</header>

{#each groups as [title, rows] (title)}
  <h2 class="lib-row-title st-title">{title}</h2>
  <div class="notes">
    {#each rows as [href, icon, name, what] (href)}
      <a class="note-item st-row" {href}>
        <span class="share-badge tint" style:--hue={HUES[icon] ?? 220}><Icon name={icon} /></span>
        <span class="note-text"><span class="note-title">{name}</span><span class="note-body">{what}</span></span>
        <span class="st-go"><Icon name="next" /></span>
      </a>
    {/each}
  </div>
{/each}

<ThisPhone /><!-- in the app: lending, under its own heading -->
<Credits full={owner} />

<style>
  .st-title { margin: 22px 4px 8px; }
  .st-title:first-of-type { margin-top: 6px; }
  .st-row { align-items: center; color: inherit; text-decoration: none; }
  .st-row .note-text { flex: 1; min-width: 0; }
  .st-go { display: grid; place-items: center; color: var(--dim); opacity: .6; transition: transform .35s var(--spring); }
  .st-go :global(svg) { width: 16px; height: 16px; }
  .st-row:active .st-go { transform: translateX(3px); }
</style>
