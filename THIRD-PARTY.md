# Third-party software and data

V-alt's own code is covered by its licence (see LICENSE). The logo and icons in `brand/`, the web app's icons in
`frontend/web/public/` and the Android app's icons were made for V-alt and are under the same licence. V-alt also
includes or uses the following.

## Bundled with the server and web app

| What | Where | Licence |
|---|---|---|
| Inter typeface, by Rasmus Andersson | `frontend/web/public/inter.ttf` | SIL Open Font License 1.1 (`frontend/web/public/licenses/inter-OFL.txt`) |
| PDF.js (`pdfjs-dist`), by Mozilla | built into the web app, for viewing PDFs | Apache License 2.0 (`frontend/web/public/licenses/pdfjs-Apache-2.0.txt`) |
| PDF.js's decoders: OpenJPEG, JBIG2 (from PDFium), QCMS, QuickJS | served beside the web app (`pdfjs/wasm`), for scanned PDFs | each licence beside its file in `pdfjs/wasm` (OpenJPEG BSD-2-Clause, PDFium BSD-3-Clause, QCMS and QuickJS MIT) |
| Svelte | compiled into the web app | MIT (`frontend/web/public/licenses/svelte-MIT.txt`) |
| English word list: the lowercase words of `web2` (Webster's Second International, 1934) as distributed with BSD and macOS in `/usr/share/dict` | `backend/words.txt.gz`, used to try spellings like "moon-man" for "moonman" | Public domain (copyright lapsed) |

| TMDB logo | `frontend/web/public/tmdb.svg`, in the credits | A trademark of The Movie Database, used as its [attribution guidelines](https://www.themoviedb.org/about/logos-attribution) ask; not covered by V-alt's licence |

V-alt's server, the Downloads add-on and the Mac helper use only Go's standard library, which is compiled into
them: BSD-3-Clause, by The Go Authors (`licenses/go-BSD-3-Clause.txt`). Release downloads include these licence
texts.

## Bundled with the Android app

| What | Licence | Notes |
|---|---|---|
| libVLC (`org.videolan.android:libvlc-all` 3.7.2), by VideoLAN | LGPL-2.1 or later | Plays films in the app. Its source is at https://code.videolan.org/videolan/vlc-android and https://code.videolan.org/videolan/vlc; the licence text is at https://www.gnu.org/licenses/old-licenses/lgpl-2.1.html. It is linked as an unmodified library, so you can swap in your own build. |
| Google Cast SDK (`com.google.android.gms:play-services-cast-framework`) | Google's Android SDK terms, not an open-source licence | Casting to Chromecast devices. Builds of the app include it, under the additional permission in `NOTICE.md`. |
| AndroidX Media3 Transformer, Effect and Common (`androidx.media3:media3-transformer` 1.4.1), by Google | Apache License 2.0 | Converts films for the NAS on a lending device's own video chip. Source: https://github.com/androidx/media |
| AndroidX MediaRouter (`androidx.mediarouter:mediarouter`) and the AndroidX libraries it brings in | Apache License 2.0 | The Cast device picker. |

## Used at build time only

| What | Licence |
|---|---|
| Vite and its plugins | MIT |
| Go toolchain | BSD-3-Clause |
| Android Gradle plugin, Gradle and the Gradle wrapper (`app/gradle/wrapper/gradle-wrapper.jar`) | Apache License 2.0 |

## Services and programs V-alt works with (installed separately, not included)

| What | Role | Notes |
|---|---|---|
| Tailscale | private access from your own devices | V-alt trusts Tailscale's identity header; nothing is exposed to the internet |
| Transmission | the download client, with the Downloads add-on | GPL-2.0 or later, runs as its own service |
| Jackett | the search service, with the Downloads add-on | GPL-2.0, runs as its own service; V-alt ships with no sites |
| ffmpeg, libjpeg-turbo | video and photo previews, repackaging | installed from your system's packages |

## The Movie Database (TMDB)

Film and series posters, descriptions and ratings come from TMDB.

**This product uses the TMDB API but is not endorsed or certified by TMDB.**

Each person running V-alt needs their own free TMDB API key; none is included.

## Services V-alt's interface talks to

| What | When | Notes |
|---|---|---|
| The Movie Database (TMDB) | Media pages, from each browser, with the owner's own API key | Film and series details and posters. This product uses the TMDB API but is not endorsed or certified by TMDB. |
| OpenSubtitles.com | Subtitles, from the Pi, with the owner's own API key | Subtitles from [OpenSubtitles.com](https://www.opensubtitles.com). |
