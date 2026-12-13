<script>
  // Everything the NAS has told you: finished downloads, and problems as they start and clear.
  import Skeleton from "../common/Skeleton.svelte";
  import Icon from "../common/Icon.svelte";
  import Empty from "../common/Empty.svelte";
  import { failed, get, post, ui } from "../../helpers/data.svelte.js";
  import { goBack, navigate } from "../../helpers/router.svelte.js";

  let items = $state(null);
  let readUpTo = $state(0);
  let problem = $state(null);

  async function refresh() {
    try {
      const d = await get("api/notifications");
      items = d.items;
      readUpTo = d.readUpTo;
      problem = null;
      // Seen now. The dots stay for this visit, so you can tell what was new.
      if (d.unread) { await post("api/notifications/read", {}); ui.unread = 0; }
    } catch (err) { problem = err.message || "Can't reach the NAS."; }
  }
  refresh();

  async function clear() {
    try { await post("api/notifications/clear", {}); items = []; ui.unread = 0; } catch (err) { failed(err); }
  }

  const GLYPH = { download: "download", alert: "info", resolved: "check", skipped: "trash", watch: "bell" };
  function day(t) {
    const d = new Date(t * 1000), now = new Date();
    const start = (x) => new Date(x.getFullYear(), x.getMonth(), x.getDate()).getTime();
    const diff = Math.round((start(now) - start(d)) / 86400000);
    return diff === 0 ? "Today" : diff === 1 ? "Yesterday" : d.toLocaleDateString(undefined, { weekday: "long", day: "numeric", month: "long" });
  }
  const time = (t) => new Date(t * 1000).toLocaleTimeString(undefined, { hour: "numeric", minute: "2-digit" });
  const groups = $derived.by(() => {
    const out = [];
    for (const n of items || []) {
      const label = day(n.time);
      if (out.at(-1)?.label !== label) out.push({ label, list: [] });
      out.at(-1).list.push(n);
    }
    return out;
  });
</script>

<header class="top">
  <button class="square" aria-label="Back" onclick={goBack}><Icon name="back" /></button>
  <div class="top-title"><h1>Notifications</h1></div>
  {#if items?.length}<button class="text-btn" onclick={clear}>Clear</button>{/if}
</header>

{#if problem && !items}
  <Empty glyph="bell" title="Notifications aren't available" text={problem} />
{:else if items && !items.length}
  <Empty glyph="bell" title="Nothing yet" text="Finished downloads and anything the NAS needs you to know about show up here." />
{:else if items}
  {#each groups as g (g.label)}
    <h2 class="note-day">{g.label}</h2>
    <div class="notes">
      {#each g.list as n (n.id)}
        <button class="note-item" onclick={() => n.link && navigate(n.link)}>
          <span class="note-glyph lvl-{n.level}"><Icon name={GLYPH[n.kind] || "info"} /></span>
          <span class="note-text">
            <span class="note-title">{n.title}{#if n.time > readUpTo}<i class="note-new" aria-label="New"></i>{/if}</span>
            {#if n.body}<span class="note-body">{n.body}</span>{/if}
          </span>
          <span class="note-time">{time(n.time)}</span>
        </button>
      {/each}
    </div>
  {/each}
  <p class="readout note-foot">To get these on your phone too, turn on Phone notifications on the NAS page.</p>
{:else}
  <Skeleton kind="rows" />
{/if}
