# Install V-alt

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
  you run yourself; V-alt ships no content and no sources. See [`vault-downloads/`](../vault-downloads).

</details>
