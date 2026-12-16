# Developing V-alt

## How it works

- `backend/`: the Go server, one package in eight files. Every file access goes through `os.Root`, so nothing
  outside the drive can be reached.
  - `main.go`: start-up, routes, sign-in, settings, the app download, and the basics every part shares (state
    files, background jobs, JSON, safe paths, serving files).
  - `files.go`: browsing, changing, uploading, the Private folder, photos, and previews (libjpeg-turbo, ffmpeg).
  - `media.go`: films and series, release names, subtitles, making a film play everywhere, casting, add-ons.
  - `lending.go`: helpers (the Mac, and members' phones) that convert films for older Chromecasts.
  - `people.go`: members, shares, notifications and Web Push, insights.
  - `nas.go`: `vault health` and the other jobs that run as root from systemd timers and path units: drive health
    and mounting, spin-down, network drives, nightly backup and restore, updates. V-alt's own service has no
    internet access, so it hands these jobs requests through files in `/var/lib/vault`, which the `.path` units
    watch.
  - `home.go`: `vault home`, lights and infrared remotes. `links.go`: `vault links`, the share-link server.
  - `server_test.go`: every test.
- `frontend/web/`: the Svelte interface, built into `backend/web/` and compiled into the program.
- `app/`: the Android app, in four files under `app/app/src/main/java/io/github/pranshur/valt/`:
  `MainActivity.java` (the shell around V-alt's pages, its bridge, updates, notifications, About, Cast options),
  `PlayerActivity.java` (the libVLC player and casting), `Downloads.java` (films kept on the phone, their screen and
  the service that fetches them) and `Lending.java` (a device lent to the NAS to convert films). Logs go to logcat
  under `valt`, `valt-player`, `valt-downloads` and `valt-lend`.
- `vault-downloads/`: the optional Downloads add-on (`main.go`: start-up, routes, sites, search; `torrents.go`: the
  download client and finished downloads). `mac-helper/`: an optional helper that lets a Mac convert films
  for older Chromecast devices on the home network.

State lives in `/var/lib/vault` on the SD card, so the NAS page still works when the drive is missing.

## Development

- `backend/`: the Go server (`go test .`); `frontend/web/`: the Svelte app (`npx vite build` writes into
  `backend/web`, which the server embeds, so build it first); `app/`: the Android app (`app/build.sh`).
- Web app tests: `cd frontend/web && npm test` (the NAS client, no browser needed); end-to-end tests:
  `node e2e/run.mjs` (needs Chrome and Go; set `CHROME` if it isn't in the usual place). Terms are in `GLOSSARY.md`.
- The web app's shared code is three files in `src/helpers/`: `logic.js` (pure functions with no page state: the
  NAS client every API call goes through, film and release names, TMDB, power, links, light looks, icons; the unit
  tests import it), `state.svelte.js` (what the app knows and does: data, routing, selection, uploads, actions, the
  Android bridge, offline downloads, NAS care), and `media.svelte.js` (films and series: playing, Discover, casting,
  conversions, My List, the TV's navigation). Each starts its parts with a `// ---- name ----` line.
- Trying a change on your own Pi before releasing it: copy `deploy.env.example` to `deploy.env`, fill it in, and
  run `./deploy.sh`. It builds this checkout and installs it over SSH; the NAS still moves on to the next release
  when one is out.
- The Android app is signed with your own key: copy `app/signing.properties.example` to `app/signing.properties`
  and follow it. A build signed with another key won't update an app installed from someone else's build.
- The Mac helper's port (`MAC_ADDR` in `backend/profile.env`, `:8099` by default) is for your home network
  only: don't forward it from your router. Every request needs the helper's key.
- Releases: push a tag `vX.Y.Z`. CI (`.github/workflows/release.yml`) builds V-alt for every processor with the
  version stamped in, and the Android app signed with the repository's secrets, and publishes them with
  `release.json` and `SHA256SUMS`. Every NAS installs it on its update schedule: it checks each file against
  `SHA256SUMS` and runs the release's own `install.sh` (`VALT_UPGRADE=1`), which reads its answers from
  `/etc/vault/install.env`. Raise `versionCode` in `app/app/build.gradle` when the app changes, or phones aren't
  offered it.

## README screens

The pictures in the README come from `frontend/web/e2e/showcase.mjs`. It fills a V-alt with Blender's open movies
(CC BY), CC0 photos, made-up documents and lights. It photographs the screens as a phone and a TV, composes them
into `docs/images`, and writes their credits to `docs/images/CREDITS.md`. The pictures are fetched once and cached.
Run it from `frontend/web` after `npx vite build`: `node e2e/showcase.mjs`.
