#!/usr/bin/env bash
# Builds V-alt's release downloads: one per processor, each with the program, its systemd units and the installer.
# Usage: scripts/release.sh [out-dir]   (CI runs it on every version tag)
set -euo pipefail
cd "$(dirname "$0")/.."
OUT="${1:-dist}"
rm -rf "$OUT" && mkdir -p "$OUT" && OUT="$(cd "$OUT" && pwd)"
(cd frontend/web && npm ci --silent && npx vite build --logLevel warn)
(cd backend && go vet ./... && go test -count=1 ./...)
for target in armv6:arm:6 armv7:arm:7 arm64:arm64: amd64:amd64:; do
  IFS=: read -r name goarch goarm <<<"$target"
  dir="$OUT/valt-linux-$name"
  mkdir -p "$dir/systemd"
  (cd backend && CGO_ENABLED=0 GOOS=linux GOARCH="$goarch" GOARM="$goarm" go build -trimpath -ldflags "-s -w" -o "$dir/vault" .)
  cp backend/systemd/* "$dir/systemd/"
  cp install.sh LICENSE README.md THIRD-PARTY.md backend/install/profile.env "$dir/"
  # The licences of what's compiled in: Go's standard library, and the web app's typeface and libraries.
  mkdir -p "$dir/licenses" && cp licenses/* frontend/web/public/licenses/* "$dir/licenses/"
  # Files owned by root in the archive, not by whoever built it.
  if tar --version 2>/dev/null | grep -q GNU; then own=(--owner=0 --group=0 --numeric-owner); else own=(--uid 0 --gid 0 --uname root --gname root); fi
  tar "${own[@]}" -czf "$OUT/valt-linux-$name.tar.gz" -C "$dir" .
  rm -rf "$dir"
done
(cd "$OUT" && sha256sum ./*.tar.gz >SHA256SUMS 2>/dev/null || shasum -a 256 ./*.tar.gz >SHA256SUMS)
ls -l "$OUT"
