# V-alt Downloads add-on

An optional add-on for [V-alt](..), the NAS, media and home app for the Raspberry Pi. It runs beside V-alt as
its own small service (`vault-downloads`, listening on the Pi only) and V-alt passes its requests through to it.

Off by default. With it on, V-alt's Media tab can search for films and series and send them to a download client.
Turn it on in **NAS → Services → Downloads add-on**.

## What it is, and what it isn't

V-alt **ships no content, hosts no content and comes with no sources**. The add-on is a front end for two
programs that you install, run and configure yourself on your own NAS:

- a **search service** that speaks Torznab (for example Jackett or Prowlarr), where *you* choose which sources to
  add, and
- a **download client** (Transmission).

V-alt adds no sources of its own, and none are suggested anywhere in this project. It's the same arrangement as
other open-source media tools that work with these services. The add-on works just as well for content you're
allowed to download: Linux and other software images, public-domain films, Creative Commons media, your own
uploads.

## Your responsibility

Copyright law differs between countries. Before turning the add-on on, V-alt shows a notice that you're
responsible for what you search for and download, and for following the law where you live; it turns on only
once you agree. Only download what you have the right to. This project gives no legal advice, and comes with no
warranty (see the licence).

## Setting it up

### Download client

Install `transmission-daemon`, stop and disable its own service, and use `systemd/extras/vault-torrents.service`
instead (it runs as the same user as V-alt, writes only to the drive, and starts after the drive is mounted). In
`/var/lib/vault-torrents/settings.json` set `rpc-bind-address` and `rpc-whitelist` to `127.0.0.1`, a
`rpc-username` and `rpc-password`, `download-dir` to `/mnt/nas/Movies`, `incomplete-dir` to
`/mnt/nas/.vault/incomplete`, and `ratio-limit` to `0` with `ratio-limit-enabled` true, so nothing seeds after it
finishes. Then tell V-alt how to reach it in `/var/lib/vault/torrents.json`:
```
{"url":"http://127.0.0.1:9091/transmission/rpc","user":"<rpc-username>","pass":"<rpc-password>"}
```
V-alt skips program files (`.exe`, `.lnk` and so on) inside film downloads, and warns about archives.

### Search service

Install a Torznab search service, for example Jackett in `/opt/Jackett` run with
`systemd/extras/jackett.service`. Make it listen on the Pi only (in Jackett's `ServerConfig.json`, set
`AllowExternal` to `false`). Then give V-alt its address and API key in `/var/lib/vault/search.json`:
```
{"url":"http://127.0.0.1:9117","key":"<API key>"}
```
Choose your sources in V-alt under **Media → Sites**. Sources behind Cloudflare's bot check can't be searched this
way; V-alt says so rather than failing silently.

## Installing the add-on

It lives in this repository's `vault-downloads/` folder and comes with every V-alt release: the installer
runs it with `systemd/vault-downloads.service`, and it answers only V-alt. Then turn it on in V-alt under **NAS → Services**.

## Licence

AGPL-3.0, like the rest of V-alt. See [LICENSE](../LICENSE).
