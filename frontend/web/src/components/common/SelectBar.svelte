<script>
  import Icon from "./Icon.svelte";
  import { changed, failed, post } from "../../helpers/state.svelte.js";
  import { askName, downloadMany, makePrivate, pickDestination, setStar, showInfo, trashMany } from "../../helpers/state.svelte.js";
  import { openLayer } from "../../helpers/state.svelte.js";
  import { endSelect, selectAll, selectedEntries, selection, sel } from "../../helpers/state.svelte.js";

  const run = (fn) => async () => { try { await fn(); } catch (err) { failed(err); } };
  const download = run(async () => { await downloadMany(selectedEntries()); await endSelect(); });
  const remove = run(async () => { const items = selectedEntries(); await endSelect(); await trashMany(items); });
  const move = () => pickDestination(selectedEntries(), "move", endSelect);

  function more() {
    const list = selectedEntries();
    const items = [
      { icon: "copy", label: "Copy to…", next: () => pickDestination(list, "copy", endSelect) },
      { icon: "star", label: "Star", run: async () => { await setStar(list, true); await endSelect(); } },
      { icon: "star-on", label: "Remove star", run: async () => { await setStar(list, false); await endSelect(); } },
      { icon: "lock", label: "Make private", run: async () => { await makePrivate(list); await endSelect(); } },
    ];
    if (list.length === 1) {
      const [e] = list;
      items.push({ icon: "info", label: "Info", next: () => showInfo(e) });
      items.push({ icon: "rename", label: "Rename", next: () => askName({
        title: "Rename", initial: e.name, action: "Rename",
        submit: async (name) => { await post("api/rename", { path: e.path, name }); changed(); queueMicrotask(endSelect); },
      }) });
    }
    openLayer("sheet", { title: `${list.length} selected`, items });
  }
</script>

<div class="selectbar" role="toolbar" aria-label="Selected items">
  <button class="bar-btn" aria-label="Cancel selection" onclick={endSelect}><Icon name="close" /><span>Done</span></button>
  <div class="sel-count" aria-live="polite"><b>{selection.size}</b><span>Selected</span></div>
  <button class="bar-btn" class:on={selection.size === sel.order.length} aria-label="Select all" onclick={selectAll}><Icon name="all" /><span>All</span></button>
  <button class="bar-btn" aria-label="Download selected" disabled={!selection.size} onclick={download}><Icon name="download" /><span>Get</span></button>
  <button class="bar-btn" aria-label="Move selected" disabled={!selection.size} onclick={move}><Icon name="move" /><span>Move</span></button>
  <button class="bar-btn" aria-label="More actions" disabled={!selection.size} onclick={more}><Icon name="more" /><span>More</span></button>
  <button class="bar-btn danger" aria-label="Move selected to Trash" disabled={!selection.size} onclick={remove}><Icon name="trash" /><span>Delete</span></button>
</div>
