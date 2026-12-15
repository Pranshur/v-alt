#!/usr/bin/env bash
# Installs V-alt on a Raspberry Pi (or any Debian-based Linux with systemd), from GitHub's prebuilt releases.
#
#   curl -fsSL https://raw.githubusercontent.com/Pranshur/v-alt/main/install.sh | sudo bash
#
# It asks for what it can't work out: your Tailscale login (the owner), where the drive is mounted, and the user to
# run as, and your time zone. Answers can also come from the environment: VALT_OWNER, VALT_ROOT, VALT_USER, VALT_TZ, VALT_VERSION (a release tag,
# default the latest) and VALT_REPO (owner/name on GitHub). Running it again upgrades V-alt and keeps its settings.
#
# The answers are kept in /etc/vault/install.env. V-alt updates itself with this same script from each new release
# (VALT_UPGRADE=1, the release already unpacked in VALT_FROM), asking nothing and leaving Tailscale as it is.
set -euo pipefail

REPO="${VALT_REPO:-Pranshur/v-alt}"
VERSION="${VALT_VERSION:-latest}"
UPGRADE="${VALT_UPGRADE:-}"
RECORD=/etc/vault/install.env
say() { printf '\033[1m%s\033[0m\n' "$*"; }
fail() { printf '\033[31m%s\033[0m\n' "$*" >&2; exit 1; }
ask() { # ask VAR "question" default
  local v="${!1:-}"
  # Only when there's someone to ask: /dev/tty can be there without a terminal behind it (over ssh, from a job).
  if [ -z "$v" ] && { : </dev/tty; } 2>/dev/null; then read -r -p "$2 [$3]: " v </dev/tty || true; fi
  printf -v "$1" '%s' "${v:-$3}"
}

[ "$(id -u)" = 0 ] || fail "Run it as root: curl -fsSL ... | sudo bash"
command -v systemctl >/dev/null || fail "V-alt needs systemd."
command -v apt-get >/dev/null || fail "V-alt's installer needs a Debian-based system (Raspberry Pi OS, DietPi, Ubuntu)."

case "$(uname -m)" in
  armv6l) ARCH=armv6 ;;
  armv7l) ARCH=armv7 ;;
  aarch64 | arm64) ARCH=arm64 ;;
  x86_64 | amd64) ARCH=amd64 ;;
  *) fail "This processor ($(uname -m)) has no V-alt build." ;;
esac

say "V-alt installer"
# What was answered last time, where the environment doesn't say otherwise.
if [ -f "$RECORD" ]; then
  while IFS='=' read -r k v; do
    case "$k" in VALT_OWNER | VALT_ROOT | VALT_USER) [ -n "${!k:-}" ] || printf -v "$k" '%s' "$v" ;; esac
  done <"$RECORD"
fi
if [ -n "$UPGRADE" ]; then
  [ -n "${VALT_OWNER:-}" ] && [ -n "${VALT_ROOT:-}" ] && [ -n "${VALT_USER:-}" ] || fail "Updating needs $RECORD, which the installer writes."
fi
# The owner: the Tailscale login that opens V-alt as its owner.
VALT_OWNER="${VALT_OWNER:-}"
ask VALT_OWNER "Your Tailscale login (email)" ""
[[ "$VALT_OWNER" == *@* ]] || fail "That doesn't look like a Tailscale login."
# The drive: the first mounted ext4 drive outside the system, if there's one, else /mnt/nas.
guess=$(findmnt -rn -t ext4 -o TARGET | grep -vE '^/$|^/boot' | head -1 || true)
ask VALT_ROOT "Where your drive is mounted" "${guess:-/mnt/nas}"
[ -n "$UPGRADE" ] || mountpoint -q "$VALT_ROOT" || fail "$VALT_ROOT isn't a mounted drive. Mount it first (see docs/INSTALL.md), then run this again."
user_guess="${SUDO_USER:-}"
[ -z "$user_guess" ] && id dietpi >/dev/null 2>&1 && user_guess=dietpi
[ -z "$user_guess" ] && id pi >/dev/null 2>&1 && user_guess=pi
ask VALT_USER "The user V-alt runs as" "${user_guess:-pi}"
id "$VALT_USER" >/dev/null 2>&1 || fail "There's no user called $VALT_USER on this machine."

# The time zone: backups, drive checks and updates run at night where you live. Fresh Pi images are often on UTC.
tz_now=$(timedatectl show -p Timezone --value 2>/dev/null || echo UTC)
[ -z "$UPGRADE" ] || VALT_TZ="$tz_now"
ask VALT_TZ "Your time zone (for example Europe/London, America/New_York, Asia/Kolkata)" "$tz_now"
if [ "$VALT_TZ" != "$tz_now" ]; then
  [ -f "/usr/share/zoneinfo/$VALT_TZ" ] || fail "$VALT_TZ isn't a time zone this system knows."
  timedatectl set-timezone "$VALT_TZ"
fi

# What V-alt uses: each package, and a program that shows it's there. An update fetches only what's missing.
needs=(ca-certificates:update-ca-certificates curl:curl rsync:rsync libjpeg-turbo-progs:djpeg smartmontools:smartctl
  hdparm:hdparm ffmpeg:ffmpeg zstd:zstd cifs-utils:mount.cifs smbclient:smbclient poppler-utils:pdftoppm)
missing=()
for n in "${needs[@]}"; do command -v "${n#*:}" >/dev/null || missing+=("${n%%:*}"); done
if [ ${#missing[@]} -gt 0 ]; then
  say "Installing what V-alt uses…"
  DEBIAN_FRONTEND=noninteractive apt-get update -qq
  DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends "${missing[@]}" >/dev/null
fi

if [ -n "$UPGRADE" ]; then
  : # Tailscale is already set up.
elif ! command -v tailscale >/dev/null; then
  say "Installing Tailscale…"
  curl -fsSL https://tailscale.com/install.sh | sh
fi
if [ -z "$UPGRADE" ] && ! tailscale status >/dev/null 2>&1; then
  say "Sign this machine in to Tailscale (with $VALT_OWNER):"
  tailscale up
fi
HOST=$(tailscale status --json | sed -n 's/.*"DNSName": *"\([^"]*\)\.".*/\1/p' | head -1)
[ -n "$HOST" ] || fail "Couldn't read this machine's Tailscale name. Is MagicDNS on in your Tailscale admin?"

if [ -n "${VALT_FROM:-}" ]; then
  tmp="$VALT_FROM" # unpacked and checked by V-alt's updater, which tidies it away
else
  say "Fetching V-alt ($VERSION, $ARCH)…"
  if [ "$VERSION" = latest ]; then url="https://github.com/$REPO/releases/latest/download"
  else url="https://github.com/$REPO/releases/download/$VERSION"; fi
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  curl -fsSL "$url/valt-linux-$ARCH.tar.gz" -o "$tmp/valt.tar.gz" || fail "Couldn't download $url/valt-linux-$ARCH.tar.gz"
  curl -fsSL "$url/SHA256SUMS" -o "$tmp/SHA256SUMS" || fail "Couldn't download $url/SHA256SUMS"
  want=$(grep "valt-linux-$ARCH.tar.gz" "$tmp/SHA256SUMS" | cut -d' ' -f1)
  [ -n "$want" ] && [ "$(sha256sum "$tmp/valt.tar.gz" | cut -d' ' -f1)" = "$want" ] || fail "The download doesn't match its checksum. Try again."
  tar -xzf "$tmp/valt.tar.gz" -C "$tmp"
fi
# Where V-alt keeps things and its ports: the install profile that came with it.
# shellcheck source=backend/install/profile.env
. "$tmp/profile.env"

install -d -o "$VALT_USER" -g "$VALT_USER" -m 755 "$STATE"
install -d -o "$VALT_USER" -g "$VALT_USER" -m 700 "$HOME_STATE"
install -m 755 "$tmp/vault" /usr/local/bin/vault.new && mv /usr/local/bin/vault.new /usr/local/bin/vault
# The Downloads add-on's service: it answers only V-alt, and does nothing until it's turned on in V-alt.
if [ -f "$tmp/vault-downloads" ]; then
  install -m 755 "$tmp/vault-downloads" /usr/local/bin/vault-downloads.new && mv /usr/local/bin/vault-downloads.new /usr/local/bin/vault-downloads
fi
subs=()
while IFS='=' read -r k v; do subs+=(-e "s|@$k@|$v|g"); done < <(grep -E '^[A-Z_]+=' "$tmp/profile.env" | grep -v '^ROOT=')
subs+=(-e "s|@OWNER@|$VALT_OWNER|g" -e "s|@HOST@|$HOST|g" -e "s|@USER@|$VALT_USER|g" -e "s|@ROOT@|$VALT_ROOT|g")
for unit in "$tmp"/systemd/*; do
  sed "${subs[@]}" "$unit" >"/etc/systemd/system/$(basename "$unit")"
done
# Memory for drive work on a small Pi: a reserve the network can always get, writes sent in steady amounts.
printf "vm.min_free_kbytes = 16384\nvm.dirty_background_bytes = 16777216\nvm.dirty_bytes = 67108864\n" >/etc/sysctl.d/90-vault.conf
sysctl -q -p /etc/sysctl.d/90-vault.conf || true
# A drive plugged in while the Pi runs is mounted at once by the health check, not up to 5 minutes later.
printf 'ACTION=="add", SUBSYSTEM=="block", ENV{DEVTYPE}=="partition", ENV{ID_PATH}=="*-usb-*", ENV{SYSTEMD_WANTS}+="vault-health.service"\n' >/etc/udev/rules.d/90-vault-drive.rules
udevadm control --reload 2>/dev/null || true
# If the Pi ever locks up, its hardware watchdog restarts it, with two minutes allowed for a clean reboot.
install -d /etc/systemd/system.conf.d
printf "[Manager]\nRuntimeWatchdogSec=15s\nRebootWatchdogSec=2min\n" >/etc/systemd/system.conf.d/vault-watchdog.conf.new
if cmp -s /etc/systemd/system.conf.d/vault-watchdog.conf.new /etc/systemd/system.conf.d/vault-watchdog.conf; then
  rm /etc/systemd/system.conf.d/vault-watchdog.conf.new
else
  mv /etc/systemd/system.conf.d/vault-watchdog.conf.new /etc/systemd/system.conf.d/vault-watchdog.conf
  systemctl daemon-reexec
fi
install -d -m 755 /etc/vault
printf 'VALT_OWNER=%s\nVALT_ROOT=%s\nVALT_USER=%s\n' "$VALT_OWNER" "$VALT_ROOT" "$VALT_USER" >"$RECORD"

systemctl daemon-reload
services=$(vault units services)
triggers=$(vault units triggers)
systemctl enable --now $services $triggers >/dev/null 2>&1
systemctl restart $services
# Timers pick up a changed schedule when they start again.
systemctl restart $triggers
if [ -f /etc/systemd/system/vault-downloads.service ] && [ -x /usr/local/bin/vault-downloads ]; then
  systemctl enable vault-downloads >/dev/null 2>&1
  systemctl restart vault-downloads
fi
systemctl restart "vault@*.service" 2>/dev/null || true
systemctl start vault-users.service 2>/dev/null || true

if [ -n "$UPGRADE" ]; then
  sleep 2
  systemctl is-active --quiet vault || fail "V-alt didn't start after updating: journalctl -u vault -n 50"
  exit 0
fi

# Private HTTPS on the tailnet: only people signed in to your Tailscale reach it.
tailscale serve --bg "http://$APP_ADDR" >/dev/null
# Share links, the one part reachable from the internet, through Tailscale Funnel; it serves only what a link names.
if ! tailscale funnel --bg --https="$LINKS_PORT" "http://$LINKS_ADDR" >/dev/null 2>&1; then
  echo "Share links need Tailscale Funnel, which is off for this tailnet. Turn it on in Tailscale's admin console"
  echo "(Access controls: allow funnel for this device), then run this installer again."
fi
sleep 2
systemctl is-active --quiet vault || fail "V-alt didn't start: journalctl -u vault -n 50"
# The Android app from the same release, for phones to get from the NAS.
say "Fetching the Android app…"
/usr/local/bin/vault care -state "$STATE" -root "$VALT_ROOT" app || true

say "V-alt is running."
echo "Open https://$HOST on your phone (signed in to Tailscale as $VALT_OWNER) and add it to your home screen."
