#!/bin/sh
set -eu

LABEL="com.ego-relay.connector"
if [ "$(uname -s)" != "Darwin" ]; then
  echo "This uninstaller only supports macOS." >&2
  exit 1
fi
if [ "$(id -u)" -eq 0 ]; then
  echo "Run this uninstaller as your normal macOS user, not root." >&2
  exit 1
fi

HOME="${HOME:?HOME is not set}"
PLIST="$HOME/Library/LaunchAgents/$LABEL.plist"
INSTALL_DIR="$HOME/Library/Application Support/ego-relay"
LOG_DIR="$HOME/Library/Logs/ego-relay"

launchctl bootout "gui/$(id -u)/$LABEL" >/dev/null 2>&1 ||
  launchctl unload -w "$PLIST" >/dev/null 2>&1 || true
rm -f "$PLIST"
rm -rf "$INSTALL_DIR"
rm -rf "$LOG_DIR"

echo "Removed LaunchAgent $LABEL and $INSTALL_DIR."
if [ -d "$HOME/Library/Caches/ego-relay/files" ]; then
  echo "Kept file bridge data at $HOME/Library/Caches/ego-relay/files"
fi
