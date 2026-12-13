# Developing V-alt

## How it works

- `backend/`: the Go server. Every file access goes through `os.Root`, so nothing outside the drive can be reached;
  on 32-bit Linux, `helpers/largefile*.go` adds the flag `os.Root` leaves out, so files over 2 GB open. Uploads are
  resumable; previews come from libjpeg-turbo and ffmpeg.
- `backend/nas/`: `vault health` and the other jobs that run as root from systemd timers and path units: drive
  health and mounting, spin-down, power off and eject, network drives, nightly backup, updates, and encrypted Web
  Push. V-alt's own service has no internet access, so it hands these jobs requests through files in
  `/var/lib/vault`, which the `.path` units watch.
- `backend/home/`: lights and infrared remotes. `backend/media/`: film and series names. `backend/thumbs/`:
  previews and scrubbing frames.
- `frontend/web/`: the Svelte interface, built into `backend/web/` and compiled into the program.
- `app/`: the Android app (a WebView shell with its own libVLC player, Cast and offline downloads).
- `vault-downloads/`: the optional Downloads add-on. `mac-helper/`: an optional helper that lets a Mac convert films
  for older Chromecast devices on the home network.

State lives in `/var/lib/vault` on the SD card, so the NAS page still works when the drive is missing.

## Development

- `backend/`: the Go server (`go test ./...`); `frontend/web/`: the Svelte app (`npx vite build` writes into
  `backend/web`, which the server embeds, so build it first); `app/`: the Android app (`app/build.sh`).
- Web app tests: `cd frontend/web && npm test` (the NAS client, no browser needed); end-to-end tests:
  `node e2e/run.mjs` (needs Chrome and Go; set `CHROME` if it isn't in the usual place). Every call to V-alt's API from the web app goes through
  `src/helpers/api.js`; terms are in `GLOSSARY.md`.
- Deploying from a computer over SSH instead of the installer: copy `deploy.env.example` to `deploy.env`, fill it in,
  and run `./deploy.sh`.
- The Android app is signed with your own key: copy `app/signing.properties.example` to `app/signing.properties`
  and follow it. A build signed with another key won't update an app installed from someone else's build.
- The Mac helper's port (`MAC_ADDR` in `backend/install/profile.env`, `:8099` by default) is for your home network
  only: don't forward it from your router. Every request needs the helper's key.
- Releases: tag `vX.Y.Z`; CI runs `scripts/release.sh` and publishes the downloads `install.sh` fetches.

## README screens

The pictures in the README come from `frontend/web/e2e/showcase.mjs`: it fills a V-alt with made-up films (posters
drawn on the spot), photos (skies and mountains drawn in the browser), documents and lights, photographs the screens
in a phone-sized Chrome, and composes them into `docs/images`. Nothing in them is real. Run it from `frontend/web`
after `npx vite build`: `node e2e/showcase.mjs`.
