<script>
  // Credits and the source offer: V-alt is under the AGPL, so everyone who uses it over the network is offered its
  // source (section 13). A changed version must point SOURCE at its own source. full: the third-party credits too.
  import { app, appCan } from "../../helpers/state.svelte.js";
  let { full = false } = $props();
  const SOURCE = "https://github.com/Pranshur/v-alt";
</script>

<footer class="credits">
  {#if full}
    <a class="tmdb-logo" href="https://www.themoviedb.org" target="_blank" rel="noopener noreferrer"><img src="./tmdb.svg" alt="The Movie Database (TMDB)" width="110" height="14" /></a>
    <p>Film and series details and posters come from <a class="link" href="https://www.themoviedb.org" target="_blank" rel="noopener noreferrer">The Movie Database (TMDB)</a>. This product uses the TMDB API but is not endorsed or certified by TMDB.</p>
    <p>Subtitles from <a class="link" href="https://www.opensubtitles.com" target="_blank" rel="noopener noreferrer">OpenSubtitles.com</a>.</p>
    <p>Typeface: Inter, by Rasmus Andersson (<a class="link" href="./licenses/inter-OFL.txt" target="_blank">SIL Open Font License</a>). PDF viewing: PDF.js, by Mozilla (<a class="link" href="./licenses/pdfjs-Apache-2.0.txt" target="_blank">Apache 2.0</a>). Built with Svelte (<a class="link" href="./licenses/svelte-MIT.txt" target="_blank">MIT</a>).</p>
  {/if}
  <p>V-alt is free software under the <a class="link" href="https://www.gnu.org/licenses/agpl-3.0.html" target="_blank" rel="noopener noreferrer">GNU AGPL-3.0</a> · <a class="link" href={SOURCE} target="_blank" rel="noopener noreferrer">Source</a>{#if appCan("about")}{" · "}<button type="button" class="link" onclick={() => app.about()}>App licences</button>{/if}</p>
</footer>
