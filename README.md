# V-alt

A private cloud drive, photo library, film library and NAS dashboard for a Raspberry Pi, reached only from your
own devices through Tailscale. Built for a Pi 2B with one USB hard drive, and light enough to run there.

- **Files**: browse, upload (resumable), move, copy, rename, star, trash and restore, search, previews of photos,
  videos, PDFs and text, storage insights and duplicate finding.
- **Photos**: a timeline by date taken, albums from folders, a full-screen viewer with pinch zoom.
- **Films and series**: a library of your films and series, with posters from TMDB, Continue watching,
  subtitles, casting to a TV, and an Android app that plays every file itself.
- **Home**: lights (colours, mixes, effects), your AC and other infrared remotes, schedules.
- **People**: give family their own private space, and share folders, media or the house with them.
- **NAS**: drive health (SMART), temperature history, power, services, phone notifications for problems and finished
  downloads, a notification history, and spin-down of the idle drive.

> **Disclaimer.** V-alt is software for your own files on your own hardware. It provides, hosts and suggests no
> content and no sources. The optional Downloads add-on is a front end for a search service (such as Jackett or
> Prowlarr) and a download client (Transmission) that *you* install and configure, with sources *you* choose; it stays
> off until you accept that you're responsible for following the law where you live. See [Legal](#legal).

There's no password: V-alt trusts the identity Tailscale attaches to each request, listens on localhost only, and lets in
one Tailscale login, the owner. The only thing reachable from the internet is a share link you make, through
Tailscale Funnel, and only the file or folder it's for.

## Requirements

- A Raspberry Pi (any from the Pi 2 on; Pi 1 and Zero too, slowly) or any Debian-based Linux with systemd.
- A USB drive formatted ext4, mounted (for example at `/mnt/nas`) with `nofail` so the Pi still boots without it:
  ```
  UUID=<your drive's UUID>  /mnt/nas  ext4  noatime,nofail,x-systemd.device-timeout=20s  0  2
  ```
- A free Tailscale account. V-alt is reached only over your tailnet, privately, with HTTPS.

## Install

On the Pi:
```
curl -fsSL https://raw.githubusercontent.com/Pranshur/v-alt/main/install.sh | sudo bash
```
It asks for your Tailscale login, where the drive is mounted and the user to run as, installs what V-alt uses and
Tailscale if needed, downloads the build for your Pi's processor, and starts V-alt. Then open the address it prints
on your phone, signed in to Tailscale, and add it to your home screen. Run it again to upgrade; settings are kept.

On Android, V-alt offers its app (Media → Library), which plays every film and series itself. In the app, tap
**Open the app** on that card and it connects by itself.

Share links (sending a file or folder to anyone, even without Tailscale) go through Tailscale Funnel on port
8443, which the installer turns on; if your tailnet doesn't allow Funnel, it says how to allow it.

### Optional: posters and film details

Get a free API key from TMDB and put it on the Pi as `/var/lib/vault/tmdb.json`, readable only by V-alt's user:
```
{"key":"<your TMDB key>"}
```

### Optional: the Downloads add-on

Off by default. It lets V-alt work with a search service and a download client that you run yourself; V-alt ships
no content and no sources. It lives in [`vault-downloads/`](vault-downloads), with what it is, your responsibility,
and how to set it up.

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

## What leaves your NAS

V-alt keeps your files on your drive. These go out, and only when the feature is used:

- **TMDB** (film and series details and posters): each browser that opens Media asks TMDB directly, with the
  owner's TMDB key and the names of titles shown. TMDB sees those devices' IP addresses.
- **OpenSubtitles.com** (subtitles): the Pi sends a film's name and a hash of its file, with the owner's key.
- **Google** (casting): the Cast button loads Google's Cast script in the browser; the Android app includes
  Google's Cast library. A film cast to a TV is fetched by the TV from your NAS.
- **YouTube** (trailers): only when you tap Trailer, which opens YouTube.
- **Tailscale**: all access goes through your tailnet; share links you make go through Tailscale Funnel.
- **Updates**: when automatic updates are on, the Pi installs its system's security updates (apt). The Android app
  updates from your own NAS, not from the internet.

## Legal

V-alt is software for your own files on your own hardware. It provides and hosts no content. The optional
Downloads add-on is a front end for services you install and configure yourself, is off until you turn it on, and
asks you to accept responsibility for following the law where you live before it does.

## Credits and licence

Copyright (C) 2026 The V-alt contributors. V-alt, including the Downloads add-on and the Mac helper, is free
software under the GNU Affero General Public License, version 3 (`AGPL-3.0-only`, see [`LICENSE`](LICENSE)): you may
use, study, change and share it, and if you run a changed version for other people, you must offer them its source.
It comes with no warranty.

See `THIRD-PARTY.md` for bundled software, fonts and data. This product uses the TMDB API but is not endorsed or
certified by TMDB. Subtitles come from [OpenSubtitles.com](https://www.opensubtitles.com).

**Additional permission under GNU AGPL version 3 section 7.** If you modify V-alt, or any covered work, by linking or
combining it with the Google Play services libraries (including the Google Cast SDK,
`com.google.android.gms:play-services-cast-framework`), or a modified version of them, containing parts covered by
the terms of Google's Android SDK licence, the licensors of V-alt grant you additional permission to convey the
resulting work. Corresponding Source for a non-source form of such a combination shall not include the source code
for the parts of those libraries used, though it does include that of the covered work.

Contributions are accepted under the same licence and permission; see [`CONTRIBUTING.md`](CONTRIBUTING.md).
