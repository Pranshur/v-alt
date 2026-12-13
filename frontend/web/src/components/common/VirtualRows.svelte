<script>
  // Draws only the rows near the screen, so a folder with thousands of items scrolls as smoothly as one with ten.
  // Every row's height is known up front, which is also why Back can return to the exact scroll position at once.
  import { onMount, untrack } from "svelte";

  let { rows, row, overscan = 700, entrance = false } = $props();
  // svelte-ignore state_referenced_locally
  let arriving = $state(entrance);
  let box = $state();
  let top = $state(0);
  let viewH = $state(typeof window === "undefined" ? 800 : window.innerHeight);

  const offsets = $derived.by(() => {
    const out = new Array(rows.length + 1);
    out[0] = 0;
    for (let i = 0; i < rows.length; i++) out[i + 1] = out[i] + rows[i].h;
    return out;
  });
  const total = $derived(offsets[rows.length] || 0);

  function find(y) {
    let lo = 0, hi = rows.length;
    while (lo < hi) {
      const mid = (lo + hi) >> 1;
      if (offsets[mid + 1] <= y) lo = mid + 1; else hi = mid;
    }
    return lo;
  }

  const first = $derived(find(Math.max(0, top - overscan)));
  const last = $derived(Math.min(rows.length, find(top + viewH + overscan) + 1));
  const visible = $derived(rows.slice(first, last));

  let frame = 0;
  function measure() {
    frame = 0;
    if (!box) return;
    top = window.scrollY - (box.getBoundingClientRect().top + window.scrollY);
    viewH = window.innerHeight;
  }
  const schedule = () => { if (!frame) frame = requestAnimationFrame(measure); };

  onMount(() => {
    measure();
    const settle = setTimeout(() => (arriving = false), 650);
    window.addEventListener("scroll", schedule, { passive: true });
    window.addEventListener("resize", schedule, { passive: true });
    return () => {
      window.removeEventListener("scroll", schedule);
      window.removeEventListener("resize", schedule);
      if (frame) cancelAnimationFrame(frame);
      clearTimeout(settle);
    };
  });

  $effect(() => { rows; untrack(schedule); });
</script>

<div class="virtual" bind:this={box} style:height="{total}px">
  {#each visible as item, i (item.key)}
    <div class="virtual-row" style:height="{item.h}px" style:transform="translateY({offsets[first + i]}px)">
      <div class="row-shell" class:arrive={arriving && first + i < 14} style:animation-delay="{(first + i) * 22}ms">{@render row(item)}</div>
    </div>
  {/each}
</div>
