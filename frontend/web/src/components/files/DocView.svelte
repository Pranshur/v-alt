<script>
  // PDFs and text files, read in the app. Pages are drawn as you reach them, so long documents stay light.
  import { onMount } from "svelte";
  import { fileURL } from "../../helpers/state.svelte.js";
  import { saveFile } from "../../helpers/state.svelte.js";

  let { entry } = $props();
  let box = $state();
  let text = $state(null);
  let truncated = $state(false);
  let pages = $state([]);
  let error = $state(null);
  let doc = null;
  let task = null;
  const LIMIT = 2_000_000;

  onMount(() => {
    let gone = false, observer = null;
    (async () => {
      try {
        const res = await fetch(fileURL(entry));
        if (!res.ok) throw new Error("the NAS answered " + res.status);
        const buf = await res.arrayBuffer();
        if (gone) return;
        if (entry.kind === "text") {
          truncated = buf.byteLength > LIMIT;
          text = new TextDecoder().decode(buf.slice(0, LIMIT));
          return;
        }
        // The legacy build: phones' and TVs' older WebViews can't run the newest one.
        const pdfjs = await import("pdfjs-dist/legacy/build/pdf.mjs");
        const worker = (await import("pdfjs-dist/legacy/build/pdf.worker.min.mjs?url")).default;
        pdfjs.GlobalWorkerOptions.workerSrc = worker;
        const files = new URL("pdfjs/", document.baseURI).href;
        task = pdfjs.getDocument({
          data: new Uint8Array(buf), isEvalSupported: false, enableScripting: false,
          wasmUrl: files + "wasm/", standardFontDataUrl: files + "standard_fonts/", cMapUrl: files + "cmaps/", iccUrl: files + "iccs/",
        });
        doc = await task.promise;
        if (gone) return;
        const first = (await doc.getPage(1)).getViewport({ scale: 1 });
        pages = Array.from({ length: doc.numPages }, (_, n) => ({ n: n + 1, ratio: first.height / first.width }));
        await Promise.resolve();
        const drawn = new Set();
        observer = new IntersectionObserver((seen) => {
          for (const s of seen) {
            const n = Number(s.target.dataset.page);
            if (s.isIntersecting && !drawn.has(n)) { drawn.add(n); draw(n, s.target); }
          }
        }, { root: box, rootMargin: "600px 0px" });
        queueMicrotask(() => box?.querySelectorAll("[data-page]").forEach((el) => observer.observe(el)));
      } catch (err) {
        console.warn("[doc] couldn't show " + entry.kind + ": " + (err?.message || err));
        if (!gone) error = err?.name === "PasswordException" ? "This PDF has a password." : "This file can't be previewed.";
      }
    })();
    // pdf.js 6 frees a document through its loading task (the document itself has no destroy any more); closing must
    // never throw, or the viewer can't close and nothing opens after it.
    return () => { gone = true; observer?.disconnect(); task?.destroy().catch(() => {}); };
  });

  async function draw(n, holder) {
    try {
      const page = await doc.getPage(n);
      const base = page.getViewport({ scale: 1 });
      const scale = Math.min(3, (holder.clientWidth * (window.devicePixelRatio || 1)) / base.width);
      const viewport = page.getViewport({ scale });
      const canvas = document.createElement("canvas");
      canvas.width = Math.floor(viewport.width);
      canvas.height = Math.floor(viewport.height);
      holder.style.aspectRatio = `${viewport.width} / ${viewport.height}`;
      await page.render({ canvas, canvasContext: canvas.getContext("2d"), viewport }).promise;
      holder.replaceChildren(canvas);
    } catch (err) { console.warn("[doc] page " + n + " couldn't be drawn: " + (err?.message || err)); }
  }
</script>

<div class="doc" bind:this={box}>
  {#if error}
    <div class="note"><div>{error}</div><button class="pill primary" onclick={() => saveFile(entry)}>Download</button></div>
  {:else if text !== null}
    <pre>{text}</pre>
    {#if truncated}<p class="micro doc-more">Showing the first 2 MB. Download it to see the rest.</p>{/if}
  {:else if pages.length}
    {#each pages as p (p.n)}<div class="pdf-page" data-page={p.n} style:aspect-ratio="1 / {p.ratio}"></div>{/each}
  {:else}
    <div class="loading"><div class="spinner" role="status" aria-label="Loading"></div></div>
  {/if}
</div>
