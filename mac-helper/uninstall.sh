#!/bin/bash
# Stops valt-mac and removes it from the login items (ffmpeg and the helper's folder stay; delete them by hand if wanted).
launchctl bootout "gui/$(id -u)/net.valt.mac" 2>/dev/null || true
rm -f "$HOME/Library/LaunchAgents/net.valt.mac.plist"
echo "valt-mac stopped and removed from login items."
