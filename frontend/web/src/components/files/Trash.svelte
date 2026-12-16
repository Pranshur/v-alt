<script>
  import Icon from "../common/Icon.svelte";
  import Empty from "../common/Empty.svelte";
  import { changed, failed, load, post, toast, ui, when } from "../../helpers/state.svelte.js";
  import { askConfirm } from "../../helpers/state.svelte.js";
  import { navigate, openLayer } from "../../helpers/state.svelte.js";

  let data = $state(null);
  let error = $state(null);
  const GLYPHS = { dir: "folder", audio: "audio", video: "video", image: "image", pdf: "pdf" };

  async function refresh() {
    try { await load("api/trash", (d) => { data = d; error = null; }); } catch (err) { if (!data) error = err; }
  }
  let last = ui.version;
  $effect(() => { if (ui.version !== last) { last = ui.version; refresh(); } });
  refresh();

  function menu(e) {
    openLayer("sheet", {
      title: e.name,
      items: [
        { icon: "restore", label: "Put back", run: async () => {
          try {
            const res = await post("api/restore", { id: e.id });
            changed();
            toast(`Put back in ${res.path.includes("/") ? res.path.slice(0, res.path.lastIndexOf("/")) : "Files"}`);
          } catch (err) { failed(err); }
        } },
        { icon: "trash", label: "Delete for good", danger: true, next: () => askConfirm({
          title: "Delete for good?", text: `"${e.name}" can't be recovered after this.`, action: "Delete",
          run: async () => { await post("api/purge", { id: e.id }); changed(); },
        }) },
      ],
    });
  }

  const empty = () => askConfirm({
    title: "Empty Trash?",
    text: `${data.entries.length} ${data.entries.length === 1 ? "item" : "items"} will be deleted for good. This can't be undone.`,
    action: "Delete all",
    run: async () => { await post("api/purge", {}); changed(); toast("Trash emptied"); },
  });
</script>

<header class="top">
  <button class="square" aria-label="Back" onclick={() => navigate("#/files/")}><Icon name="back" /></button>
  <div class="top-title">
    <h1>Trash</h1>
    <span class="readout">{#if data}Deleted for good after {data.days} days{/if}</span>
  </div>
  {#if data?.entries.length}<button class="text-btn danger" onclick={empty}>Empty</button>{/if}
</header>
{#if error?.offline}
  <Empty glyph="drive" title="The drive isn't connected" text="Trash is kept on the drive." />
{:else if error}
  <Empty glyph="info" title="Can't load this" text={error.message}><button class="pill" onclick={refresh}>Try again</button></Empty>
{:else if data && !data.entries.length}
  <Empty glyph="trash" title="Trash is empty" text="Things you delete stay here for a while." />
{:else if data}
  {#each data.entries as e (e.id)}
    <div class="row" style:height="64px">
      <button class="row-open" onclick={() => menu(e)}>
        <span class="row-thumb"><Icon name={GLYPHS[e.kind] || "file"} /></span>
        <span class="row-text">
          <span class="row-name">{e.name}</span>
          <span class="row-meta">From {e.path.includes("/") ? e.path.slice(0, e.path.lastIndexOf("/")) : "Files"} · {when(e.deleted)}{#if e.keep} · goes {e.keep - Math.floor((Date.now() / 1000 - e.deleted) / 86400) <= 1 ? "tomorrow" : `in ${e.keep - Math.floor((Date.now() / 1000 - e.deleted) / 86400)} days`}{/if}</span>
        </span>
      </button>
      <button class="more" aria-label="Options for {e.name}" onclick={() => menu(e)}><Icon name="more" /></button>
    </div>
  {/each}
{/if}
