#!/usr/bin/env bash
# Validate macos/install.sh and macos/uninstall.sh on macOS-like paths without
# touching launchd, by faking uname/id/launchctl. Safe to run on Linux CI.
set -euo pipefail

ROOT="$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

FAKEBIN="$TMP/bin"
PKG="$TMP/pkg"
HOME_DIR="$TMP/home"
LOG="$TMP/launchctl.log"
mkdir -p "$FAKEBIN" "$PKG" "$HOME_DIR"
export HOME="$HOME_DIR"
export PATH="$FAKEBIN:$PATH"
export LAUNCHCTL_LOG="$LOG"
export FAKE_ARCH="arm64"

cat > "$FAKEBIN/uname" <<'EOF'
#!/bin/sh
case "${1:-}" in
  -s) echo Darwin ;;
  -m) echo "${FAKE_ARCH:-arm64}" ;;
  *) echo Darwin ;;
esac
EOF
cat > "$FAKEBIN/id" <<'EOF'
#!/bin/sh
echo 501
EOF
cat > "$FAKEBIN/launchctl" <<'EOF'
#!/bin/sh
echo "$*" >> "$LAUNCHCTL_LOG"
exit 0
EOF
chmod +x "$FAKEBIN/uname" "$FAKEBIN/id" "$FAKEBIN/launchctl"

cp "$ROOT/macos/install.sh" "$ROOT/macos/uninstall.sh" \
  "$ROOT/macos/connector.example.json" "$PKG/"
printf 'arm64-bin\n' > "$PKG/ego-relay-darwin-arm64"
printf 'amd64-bin\n' > "$PKG/ego-relay-darwin-amd64"

# 1. Public package: example config is copied, LaunchAgent is written but not loaded.
sh "$PKG/install.sh" > "$TMP/public.out"
CFG="$HOME/Library/Application Support/ego-relay/connector.json"
PLIST="$HOME/Library/LaunchAgents/com.ego-relay.connector.plist"
test -f "$CFG"
test -f "$PLIST"
test "$(stat -c '%a' "$CFG")" = "600"
! grep -q '^bootstrap ' "$LOG"
python3 - "$PLIST" "$HOME" <<'PY'
import plistlib, sys
plist, home = sys.argv[1:]
with open(plist, 'rb') as f:
    p = plistlib.load(f)
assert p['Label'] == 'com.ego-relay.connector', p
assert p['ProgramArguments'][0].endswith('/Library/Application Support/ego-relay/ego-relay'), p
assert p['ProgramArguments'][1:3] == ['connector', '--config'], p
assert p['ProgramArguments'][3].endswith('/Library/Application Support/ego-relay/connector.json'), p
assert p['EnvironmentVariables']['HOME'] == home, p
assert p['EnvironmentVariables']['PATH'].split(':')[0] == home + '/.local/bin', p
assert p['RunAtLoad'] is True and p['KeepAlive'] is True, p
PY

# 2. Fill in the config and re-run: the LaunchAgent should load.
python3 - "$CFG" <<'PY'
import json, sys
p = sys.argv[1]
d = json.load(open(p))
d['relay_url'] = 'https://relay.test:8009'
d['token'] = 'test-browser-token'
json.dump(d, open(p, 'w'))
PY
sh "$PKG/install.sh" > "$TMP/private.out"
grep -q '^bootstrap ' "$LOG"

# 3. Upgrade replaces the binary but preserves the existing config.
printf 'new-arm64-bin\n' > "$PKG/ego-relay-darwin-arm64"
sh "$PKG/install.sh" > /dev/null
test "$(cat "$HOME/Library/Application Support/ego-relay/ego-relay")" = "new-arm64-bin"
grep -q 'relay.test' "$CFG"
test "$(stat -c '%a' "$CFG")" = "600"

# 4. Uninstall removes the agent and install dir, but keeps file-bridge data.
mkdir -p "$HOME/Library/Caches/ego-relay/files"
echo data > "$HOME/Library/Caches/ego-relay/files/keep"
sh "$PKG/uninstall.sh" > "$TMP/uninstall.out"
test ! -f "$PLIST"
test ! -d "$HOME/Library/Application Support/ego-relay"
test ! -d "$HOME/Library/Logs/ego-relay"
test -f "$HOME/Library/Caches/ego-relay/files/keep"

# 5. x86_64 selects the amd64 binary.
export FAKE_ARCH="x86_64"
rm -rf "$HOME/Library"
sh "$PKG/install.sh" > /dev/null
# For x86_64 the installer must have chosen the amd64 dummy, not arm64.
test "$(cat "$HOME/Library/Application Support/ego-relay/ego-relay")" = "amd64-bin"

echo "macos installer test ok"
