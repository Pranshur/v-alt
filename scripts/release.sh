#!/usr/bin/env bash
# Builds V-alt's release downloads: one per processor, each with the program, its systemd units and the installer.
# Usage: scripts/release.sh [out-dir] [version] [owner/repo]   (CI runs it on every version tag)
# The version (v1.2.3) and the repository are stamped into the program: it updates itself from that repository's
# releases when a newer version is out.
set -euo pipefail
cd "$(dirname "$0")/.."
OUT="${1:-dist}"
VERSION="${2:-$(git describe --tags --always 2>/dev/null || echo dev)}"
REPO="${3:-Pranshur/v-alt}"
STAMP="-s -w -X main.Version=$VERSION -X main.Repo=$REPO"
rm -rf "$OUT" && mkdir -p "$OUT" && OUT="$(cd "$OUT" && pwd)"
(cd frontend/web && npm ci --silent && npx vite build --logLevel warn)
# The tests already ran in CI on this very commit before it was merged; only vet here, so a release isn't a minute slower.
(cd backend && go vet ./...)
(cd vault-downloads && go vet ./...)
for target in armv6:arm:6 armv7:arm:7 arm64:arm64: amd64:amd64:; do
  IFS=: read -r name goarch goarm <<<"$target"
  dir="$OUT/valt-linux-$name"
  mkdir -p "$dir/systemd"
  (cd backend && CGO_ENABLED=0 GOOS=linux GOARCH="$goarch" GOARM="$goarm" go build -trimpath -ldflags "$STAMP" -o "$dir/vault" .)
  (cd vault-downloads && CGO_ENABLED=0 GOOS=linux GOARCH="$goarch" GOARM="$goarm" go build -trimpath -ldflags "-s -w" -o "$dir/vault-downloads" .)
  cp backend/systemd/* vault-downloads/systemd/vault-downloads.service "$dir/systemd/"
  cp install.sh LICENSE NOTICE.md README.md THIRD-PARTY.md backend/profile.env "$dir/"
  # The licences of what's compiled in: Go's standard library, and the web app's typeface and libraries.
  mkdir -p "$dir/licenses" && cp licenses/* frontend/web/public/licenses/* "$dir/licenses/"
  # Files owned by root in the archive, not by whoever built it.
  if tar --version 2>/dev/null | grep -q GNU; then own=(--owner=0 --group=0 --numeric-owner); else own=(--uid 0 --gid 0 --uname root --gname root); fi
  tar "${own[@]}" -czf "$OUT/valt-linux-$name.tar.gz" -C "$dir" .
  rm -rf "$dir"
done
# What the NAS reads first: this release's version (and its Android app's, which CI adds beside it).
printf '{"version":"%s"}\n' "$VERSION" >"$OUT/release.json"
scripts/release-sums.sh "$OUT"
ls -l "$OUT"
