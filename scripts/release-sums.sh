#!/usr/bin/env bash
# Writes a release folder's SHA256SUMS, over every file in it: the NAS checks each download against it.
set -euo pipefail
cd "$1"
rm -f SHA256SUMS
files=$(ls | grep -v '^SHA256SUMS$')
# shellcheck disable=SC2086
if command -v sha256sum >/dev/null; then sha256sum $files >SHA256SUMS.new; else shasum -a 256 $files >SHA256SUMS.new; fi
mv SHA256SUMS.new SHA256SUMS
