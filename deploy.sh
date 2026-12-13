#!/usr/bin/env bash
# Build Vault for the Pi 2B, install it and its health check, and point Tailscale's private HTTPS address at it.
# Usage: ./deploy.sh   (settings in deploy.env; see deploy.env.example)
set -euo pipefail
cd "$(dirname "$0")"
[ -f deploy.env ] || { echo "Copy deploy.env.example to deploy.env and fill it in first."; exit 1; }
# shellcheck source=/dev/null
. ./deploy.env
: "${PI_HOST:?}" "${SSH_KEY:?}" "${OWNER:?}" "${HOST:?}"
# Where V-alt keeps things and its ports: the install profile, shared with the programs and the installer.
# shellcheck source=backend/install/profile.env
. backend/install/profile.env
# The Pi's user that runs V-alt, and where its drive is mounted.
: "${NAS_USER:?Set NAS_USER in deploy.env: the Pi user that runs V-alt}"
NAS_ROOT="${NAS_ROOT:-$ROOT}"
# The units' @KEY@s: everything in the profile, then this Pi's own.
UNIT_SED=()
while IFS='=' read -r k v; do UNIT_SED+=(-e "s|@$k@|$v|g"); done < <(grep -E '^[A-Z_]+=' backend/install/profile.env | grep -v '^ROOT=')
UNIT_SED+=(-e "s|@OWNER@|$OWNER|g" -e "s|@HOST@|$HOST|g" -e "s|@USER@|$NAS_USER|g" -e "s|@ROOT@|$NAS_ROOT|g")
# A private Go and Node, if this computer keeps them apart from the system's (VAULT_TOOLCHAIN in deploy.env).
if [ -n "${VAULT_TOOLCHAIN:-}" ] && [ -d "$VAULT_TOOLCHAIN/go" ]; then
  T="$VAULT_TOOLCHAIN"
  export GOTOOLCHAIN=local GOPATH="$T/gohome" GOCACHE="$T/gohome/cache"
  export PATH="$T/go/bin:$T/node/bin:$PATH"
fi
# One connection to the Pi, shared by every step.
SOCK=$(mktemp -u "${TMPDIR:-/tmp}/valt-ssh.XXXXXX")
PI=(ssh -i "$SSH_KEY" -o IdentitiesOnly=yes -o BatchMode=yes -o ConnectTimeout=10 -o ServerAliveInterval=10 -o ServerAliveCountMax=12
  -o ControlMaster=auto -o ControlPath="$SOCK" -o ControlPersist=120 "root@$PI_HOST")
# Built for the Pi's own processor.
case "$("${PI[@]}" uname -m)" in
  armv6l) BUILD=(GOARCH=arm GOARM=6) ;;
  armv7l) BUILD=(GOARCH=arm GOARM=7) ;;
  aarch64 | arm64) BUILD=(GOARCH=arm64) ;;
  x86_64 | amd64) BUILD=(GOARCH=amd64) ;;
  *) echo "This Pi's processor has no V-alt build." >&2; exit 1 ;;
esac

# Updating restarts V-alt, which stops a conversion part way (it then starts again from the beginning). So a deploy
# waits for none to be running, unless FORCE=1 says otherwise.
if [ "${FORCE:-}" != 1 ] && "${PI[@]}" 'test -s '"$STATE"'/everywhere-now.json' 2>/dev/null; then
  echo "A film is being converted right now; deploying would restart it. Wait for it to finish, or run with FORCE=1." >&2
  exit 3
fi

(cd frontend/web && npx vite build --logLevel warn)
(cd backend && go test -count=1 ./...)
OUT=$(mktemp)
trap 'rm -f "$OUT"; ssh -o ControlPath="$SOCK" -O exit "root@$PI_HOST" 2>/dev/null || true' EXIT
(cd backend && env CGO_ENABLED=0 GOOS=linux "${BUILD[@]}" go build -trimpath -ldflags "-s -w" -o "$OUT" .)
ls -l "$OUT"

"${PI[@]}" 'cat > /usr/local/bin/vault.new && chmod 755 /usr/local/bin/vault.new' < "$OUT"
# The Downloads add-on, from its own repository beside this one, if it's there: built, sent, and run beside Vault.
ADDON=vault-downloads
if [ -d "$ADDON" ]; then
  (cd "$ADDON" && go test -count=1 ./... && env CGO_ENABLED=0 GOOS=linux "${BUILD[@]}" go build -trimpath -ldflags "-s -w" -o "$OUT.addon" .)
  "${PI[@]}" 'cat > /usr/local/bin/vault-downloads.new && chmod 755 /usr/local/bin/vault-downloads.new && mv /usr/local/bin/vault-downloads.new /usr/local/bin/vault-downloads' < "$OUT.addon"
  rm -f "$OUT.addon"
  sed "${UNIT_SED[@]}" "$ADDON/systemd/vault-downloads.service" | "${PI[@]}" 'cat > /etc/systemd/system/vault-downloads.service'
fi
# The Android app (app/build.sh makes it): sent only when it has changed, with a note of its version, for
# phones to download from Vault and to know when theirs is out of date.
# The Android app: one APK per kind of processor (64-bit phones; 32-bit TVs). Sent when the 64-bit one has changed;
# version.json last, so a phone never sees a new version before its file is there.
APK=app/app/build/outputs/apk/release/app-arm64-v8a-release.apk
APK32=app/app/build/outputs/apk/release/app-armeabi-v7a-release.apk
if [ -f "$APK" ]; then
  sum=$(md5 -q "$APK" 2>/dev/null || md5sum "$APK" | cut -d' ' -f1)
  have=$("${PI[@]}" 'md5sum '"$STATE"'/app/vault.apk 2>/dev/null | cut -d" " -f1' || true)
  if [ "$sum" != "$have" ]; then
    "${PI[@]}" 'install -d -o '"$NAS_USER"' -g '"$NAS_USER"' -m 755 '"$STATE"'/app && cat > '"$STATE"'/app/vault.apk.new' < "$APK"
    if [ -f "$APK32" ]; then "${PI[@]}" 'cat > '"$STATE"'/app/vault-armv7.apk.new && chown '"$NAS_USER"':'"$NAS_USER"' '"$STATE"'/app/vault-armv7.apk.new && mv '"$STATE"'/app/vault-armv7.apk.new '"$STATE"'/app/vault-armv7.apk' < "$APK32"; fi
    node -e 'const m=require("./app/app/build/outputs/apk/release/output-metadata.json").elements[0]; process.stdout.write(JSON.stringify({version:m.versionCode,name:m.versionName}))' |
      "${PI[@]}" 'cat > '"$STATE"'/app/version.json.new && cd '"$STATE"'/app && chown '"$NAS_USER"':'"$NAS_USER"' vault.apk.new version.json.new && mv vault.apk.new vault.apk && mv version.json.new version.json'
    echo "app: sent"
  fi
fi
# Every unit in backend/systemd; which run always and which are triggers is V-alt's own list (vault units).
for unit in $(ls backend/systemd); do
  sed "${UNIT_SED[@]}" "backend/systemd/$unit" | "${PI[@]}" "cat > /etc/systemd/system/$unit"
done
"${PI[@]}" 'set -e
command -v djpeg >/dev/null || DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends libjpeg-turbo-progs >/dev/null
# Network drives: mounting shared folders, and asking a computer which it shares.
command -v mount.cifs >/dev/null && command -v smbclient >/dev/null || DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends cifs-utils smbclient >/dev/null
command -v pdftoppm >/dev/null || DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends poppler-utils >/dev/null
command -v zstd >/dev/null || DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends zstd >/dev/null
install -d -o '"$NAS_USER"' -g '"$NAS_USER"' -m 755 '"$STATE"'
install -d -o '"$NAS_USER"' -g '"$NAS_USER"' -m 700 '"$HOME_STATE"'
mv /usr/local/bin/vault.new /usr/local/bin/vault
# A drive plugged into the Pi while it runs (left out at boot, where its spin-up dips the power): the health check
# runs the moment it appears, which mounts it and brings back everything that needs it, not up to 5 minutes later.
printf '"'"'ACTION=="add", SUBSYSTEM=="block", ENV{DEVTYPE}=="partition", ENV{ID_PATH}=="*-usb-*", ENV{SYSTEMD_WANTS}+="vault-health.service"\n'"'"' > /etc/udev/rules.d/90-vault-drive.rules
udevadm control --reload
# Memory for heavy drive work on a 1 GB Pi: a reserve the network card can always get (it shares the one USB link with
# the drive), and writes sent to the drive in small steady amounts rather than hundreds of megabytes at once.
printf "vm.min_free_kbytes = 16384\nvm.dirty_background_bytes = 16777216\nvm.dirty_bytes = 67108864\n" > /etc/sysctl.d/90-vault.conf
sysctl -q -p /etc/sysctl.d/90-vault.conf
# If the Pi ever locks up, its hardware watchdog restarts it, with two minutes allowed for a clean reboot.
install -d /etc/systemd/system.conf.d
printf "[Manager]\nRuntimeWatchdogSec=15s\nRebootWatchdogSec=2min\n" > /etc/systemd/system.conf.d/vault-watchdog.conf.new
if cmp -s /etc/systemd/system.conf.d/vault-watchdog.conf.new /etc/systemd/system.conf.d/vault-watchdog.conf; then
  rm /etc/systemd/system.conf.d/vault-watchdog.conf.new
else
  mv /etc/systemd/system.conf.d/vault-watchdog.conf.new /etc/systemd/system.conf.d/vault-watchdog.conf
  systemctl daemon-reexec
fi
systemctl daemon-reload
SERVICES=$(/usr/local/bin/vault units services)
TRIGGERS=$(/usr/local/bin/vault units triggers)
systemctl enable $SERVICES $TRIGGERS >/dev/null 2>&1
systemctl restart $SERVICES
# The Downloads add-on, where it was sent: running beside Vault, restarted with it.
if [ -f /etc/systemd/system/vault-downloads.service ]; then systemctl enable vault-downloads >/dev/null 2>&1; systemctl restart vault-downloads; fi
# The Vaults of the people let in run the same program, so they restart with it.
systemctl restart "vault@*.service" 2>/dev/null || true
systemctl start $TRIGGERS
systemctl start vault-users.service
systemctl restart vault-health.timer
sleep 3
systemctl is-active vault
tailscale serve status | head -3'
