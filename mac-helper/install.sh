#!/bin/bash
# Sets up valt-mac on this Mac: ffmpeg (a standalone build, into the helper's own folder; nothing system-wide) and the
# helper as a login item (a LaunchAgent: starts with the Mac, restarts if it stops). Undo: uninstall.sh.
set -euo pipefail
DATA="$HOME/Library/Application Support/valt-mac"
FF="$DATA/ffmpeg"
AGENT="$HOME/Library/LaunchAgents/net.valt.mac.plist"

if [ ! -x "$FF/ffmpeg" ] || [ ! -x "$FF/ffprobe" ]; then
  echo "Getting ffmpeg 9.1 (evermeet.cx, the usual macOS build)…"
  mkdir -p "$FF/dl"
  curl -fL --progress-bar -o "$FF/dl/ffmpeg.zip" "https://evermeet.cx/ffmpeg/ffmpeg-9.1.zip"
  curl -fL --progress-bar -o "$FF/dl/ffprobe.zip" "https://evermeet.cx/ffmpeg/ffprobe-9.1.zip"
  unzip -o -q "$FF/dl/ffmpeg.zip" -d "$FF"
  unzip -o -q "$FF/dl/ffprobe.zip" -d "$FF"
  xattr -d com.apple.quarantine "$FF/ffmpeg" "$FF/ffprobe" 2>/dev/null || true
fi
"$FF/ffmpeg" -hide_banner -encoders 2>/dev/null | grep -q h264_videotoolbox || { echo "This ffmpeg can't use the Mac's video hardware."; exit 1; }
echo "ffmpeg: $("$FF/ffmpeg" -hide_banner -version | head -1)"

[ -x "$DATA/valt-mac" ] && [ -s "$DATA/key" ] || { echo "The helper or its key is missing in $DATA."; exit 1; }
# The NAS: given as the first argument (its address on the home network), or else the Pi in ../deploy.env.
HOST="${1:-}"
[ -z "$HOST" ] && [ -f "$(dirname "$0")/../deploy.env" ] && HOST="$(sed -n 's/^PI_HOST=\([^ #]*\).*/\1/p' "$(dirname "$0")/../deploy.env")"
[ -n "$HOST" ] || [ -s "$DATA/nas" ] || { echo "Usage: install.sh <the Pi's address on your home network>"; exit 1; }
[ -n "$HOST" ] && echo "http://$HOST:8099" > "$DATA/nas"
echo "NAS: $(cat "$DATA/nas")"
mkdir -p "$HOME/Library/LaunchAgents"
cat > "$AGENT" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>net.valt.mac</string>
  <key>ProgramArguments</key><array><string>$DATA/valt-mac</string></array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ProcessType</key><string>Background</string>
  <key>LowPriorityIO</key><true/>
  <key>Nice</key><integer>10</integer>
  <key>StandardOutPath</key><string>$HOME/Library/Logs/valt-mac.log</string>
  <key>StandardErrorPath</key><string>$HOME/Library/Logs/valt-mac.log</string>
</dict>
</plist>
PLIST
launchctl bootout "gui/$(id -u)/net.valt.mac" 2>/dev/null || true
launchctl bootstrap "gui/$(id -u)" "$AGENT"
echo "valt-mac is running. Its log: ~/Library/Logs/valt-mac.log"
