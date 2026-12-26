#!/bin/sh
set -eu

LABEL="com.ego-relay.connector"
OS="$(uname -s)"
if [ "$OS" != "Darwin" ]; then
  echo "This installer only supports macOS (found $OS)." >&2
  exit 1
fi
if [ "$(id -u)" -eq 0 ]; then
  echo "Run this installer as your normal macOS user, not root." >&2
  exit 1
fi

HOME="${HOME:?HOME is not set}"
SCRIPT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
INSTALL_DIR="$HOME/Library/Application Support/ego-relay"
PLIST_DIR="$HOME/Library/LaunchAgents"
PLIST="$PLIST_DIR/$LABEL.plist"
LOG_DIR="$HOME/Library/Logs/ego-relay"

uname_arch="$(uname -m)"
case "$uname_arch" in
  arm64) BIN_NAME="ego-relay-darwin-arm64" ;;
  x86_64) BIN_NAME="ego-relay-darwin-amd64" ;;
  *)
    echo "Unsupported macOS architecture: $uname_arch" >&2
    exit 1
    ;;
esac

SRC_BIN="$SCRIPT_DIR/$BIN_NAME"
if [ ! -f "$SRC_BIN" ]; then
  echo "Missing $BIN_NAME in $SCRIPT_DIR" >&2
  exit 1
fi

xml_escape() {
  printf '%s' "$1" | sed \
    -e 's/&/\&amp;/g' \
    -e 's/</\&lt;/g' \
    -e 's/>/\&gt;/g' \
    -e 's/"/\&quot;/g' \
    -e "s/'/\&apos;/g"
}

mkdir -p "$INSTALL_DIR" "$PLIST_DIR" "$LOG_DIR"

# Stop an existing agent before replacing the binary. "not loaded" is fine.
launchctl bootout "gui/$(id -u)/$LABEL" >/dev/null 2>&1 || true
sleep 1

TMP_BIN="$INSTALL_DIR/ego-relay.new"
cp "$SRC_BIN" "$TMP_BIN"
chmod 755 "$TMP_BIN"
mv -f "$TMP_BIN" "$INSTALL_DIR/ego-relay"
# The binary is not notarized. Remove the browser download quarantine bit from
# this executable if present; verify the package hash before installing.
if command -v xattr >/dev/null 2>&1; then
  xattr -d com.apple.quarantine "$INSTALL_DIR/ego-relay" >/dev/null 2>&1 || true
fi

CFG="$INSTALL_DIR/connector.json"
NEED_CONFIG=0
if [ ! -f "$CFG" ]; then
  if [ -f "$SCRIPT_DIR/connector.json" ]; then
    cp "$SCRIPT_DIR/connector.json" "$CFG"
  else
    EXAMPLE="$SCRIPT_DIR/connector.example.json"
    if [ ! -f "$EXAMPLE" ]; then
      echo "Missing $EXAMPLE; create connector.json with relay_url and a browser token." >&2
      exit 1
    fi
    cp "$EXAMPLE" "$CFG"
    NEED_CONFIG=1
  fi
fi
chmod 600 "$CFG"

# Do not start with the public example placeholders.
if grep -Eq '"relay_url"[[:space:]]*:[[:space:]]*"https://relay\.example\.com"' "$CFG" ||
   grep -Eq '"token"[[:space:]]*:[[:space:]]*"<browser token>"' "$CFG"; then
  NEED_CONFIG=1
fi

INSTALL_X="$(xml_escape "$INSTALL_DIR")"
HOME_X="$(xml_escape "$HOME")"
LOG_X="$(xml_escape "$LOG_DIR")"
PATH_VALUE="$HOME/.local/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
PATH_X="$(xml_escape "$PATH_VALUE")"

cat > "$PLIST" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>${LABEL}</string>
  <key>ProgramArguments</key>
  <array>
    <string>${INSTALL_X}/ego-relay</string>
    <string>connector</string>
    <string>--config</string>
    <string>${INSTALL_X}/connector.json</string>
  </array>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
  <key>ThrottleInterval</key>
  <integer>10</integer>
  <key>WorkingDirectory</key>
  <string>${INSTALL_X}</string>
  <key>EnvironmentVariables</key>
  <dict>
    <key>HOME</key>
    <string>${HOME_X}</string>
    <key>PATH</key>
    <string>${PATH_X}</string>
  </dict>
  <key>StandardOutPath</key>
  <string>${LOG_X}/launchd.out.log</string>
  <key>StandardErrorPath</key>
  <string>${LOG_X}/launchd.err.log</string>
</dict>
</plist>
EOF
chmod 644 "$PLIST"

if [ "$NEED_CONFIG" -eq 1 ]; then
  echo "Installed: $INSTALL_DIR"
  echo "LaunchAgent: $PLIST (not loaded yet)"
  echo "Created $CFG from connector.example.json."
  echo "Edit relay_url and token in:"
  echo "  $CFG"
  echo "Then rerun this script."
  exit 0
fi

if launchctl bootstrap "gui/$(id -u)" "$PLIST"; then
  echo "Installed: $INSTALL_DIR"
  echo "LaunchAgent: $LABEL"
  echo "Log: $INSTALL_DIR/connector.log"
  echo "Check that ego(lite) is running, then verify the browser is online in the relay UI."
else
  echo "LaunchAgent was written but could not be loaded." >&2
  echo "Run this installer from a logged-in Terminal session, or load it with:" >&2
  echo "  launchctl bootstrap gui/$(id -u) \"$PLIST\"" >&2
  exit 1
fi
