<p align="center">
  <img src="docs/images/hero.png" alt="V-alt on three phones: a photo timeline, a film library with posters, and a home screen with lights and an AC">
</p>

<p align="center">
  <b>Your own cloud, on a Raspberry Pi.</b><br>
  Files, photos, films and series, and your home's lights, in one app that runs on a small computer in your house<br>
  and is reached only by your own devices.
</p>

<p align="center">
  <a href="#install">Install</a> ·
  <a href="#whats-inside">What's inside</a> ·
  <a href="#private-by-design">Private by design</a> ·
  <a href="docs/DEVELOPMENT.md">Develop</a> ·
  <a href="#legal">Legal</a>
</p>

---

## What's inside

### Films and series, like a streaming service, from your own drive

A library with posters, Continue watching, seasons and episodes, subtitles found for you, and casting to your TV.
The Android app plays every file as it is, whatever its format, and keeps films for offline viewing.

<p align="center"><img src="docs/images/media.png" alt="The film library, a film's page and a series' page"></p>

### Your photos and files, everywhere

A timeline of every photo by the day it was taken, albums from your folders, and a file browser with previews,
search, stars, a trash you can undo, resumable uploads and a PIN-locked Private folder. Share a folder with family,
or send anyone a link that runs out when you say.

<p align="center"><img src="docs/images/photos.png" alt="Files with folder previews, and the photo timeline"></p>

### Your home, and the box that runs it

Lights with colours and scenes, your AC and other infrared remotes, and schedules. The NAS page watches the drive's
health and temperature, the Pi's power, backups and updates, and tells your phone only when something needs you.

<p align="center"><img src="docs/images/home.png" alt="The home screen, a light's controls, and the NAS dashboard"></p>

### And on a big screen

The same app on a laptop or tablet, and a TV app for the living room.

<p align="center"><img src="docs/images/desktop-library.png" alt="The film library in a desktop browser"></p>

## Private by design

- **Only your devices.** V-alt listens on the Pi alone and is reached through [Tailscale](https://tailscale.com), so
  there is no port open on your router and no password to guess: it knows you by your Tailscale login.
- **Your family, separately.** Give people their own space with a storage limit. You see how much they use, never
  what they keep.
- **Nothing leaves without a reason.** The few things that do (film posters, subtitles, casting) are listed
  [below](#what-leaves-your-nas), and none of them are your files.
- **Small and sturdy.** Built for a Raspberry Pi 2 with one USB drive. It sleeps the drive when idle, works when the
  drive is unplugged, and tidies up after a power cut.

## Install

You need a Raspberry Pi (a Pi 2 or newer; any Debian-based Linux with systemd works too), a USB drive formatted ext4,
and a free Tailscale account. Mount the drive with `nofail`, so the Pi still starts without it:

```
UUID=<your drive's UUID>  /mnt/nas  ext4  noatime,nofail,x-systemd.device-timeout=20s  0  2
```

Then, on the Pi:

```
curl -fsSL https://raw.githubusercontent.com/Pranshur/v-alt/main/install.sh | sudo bash
```

It asks for your Tailscale login, where the drive is mounted and the user to run as, sets everything up, and prints
the address to open on your phone. Add it to your home screen. On Android, Media → Library offers the app.

From then on V-alt keeps itself up to date: it installs each new release, with the Pi's security updates, daily,
weekly or monthly at the time you choose under **NAS → Updates**.

<details>
<summary><b>Optional extras</b>: posters, share links, the Downloads add-on</summary>

- **Posters and film details**: get a free API key from TMDB and put it on the Pi as `/var/lib/vault/tmdb.json`,
  readable only by V-alt's user: `{"key":"<your TMDB key>"}`.
- **Share links** (sending a file or folder to anyone, even without Tailscale) go through Tailscale Funnel on port
  8443, which the installer turns on. If your tailnet doesn't allow Funnel, it says how to allow it.
- **The Downloads add-on** is off until you turn it on. It works with a search service and a download client that
  you run yourself; V-alt ships no content and no sources. See [`vault-downloads/`](vault-downloads).

</details>

> V-alt is software for your own files on your own hardware. It provides, hosts and suggests no content and no
> sources. See [Legal](#legal).

## What leaves your NAS

V-alt keeps your files on your drive. These go out, and only when the feature is used:

- **TMDB** (film and series details and posters): each browser that opens Media asks TMDB directly, with the
  owner's TMDB key and the names of titles shown. TMDB sees those devices' IP addresses.
- **OpenSubtitles.com** (subtitles): the Pi sends a film's name and a hash of its file, with the owner's key.
- **Google** (casting): the Cast button loads Google's Cast script in the browser; the Android app includes
  Google's Cast library. A film cast to a TV is fetched by the TV from your NAS.
- **YouTube** (trailers): only when you tap Trailer, which opens YouTube.
- **Tailscale**: all access goes through your tailnet; share links you make go through Tailscale Funnel.
- **Updates**: on the schedule you pick on the NAS page, the Pi fetches V-alt's newest release from GitHub (and
  its Android app), and its system's security updates (apt). Phones get the app from your NAS, not from the
  internet.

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
