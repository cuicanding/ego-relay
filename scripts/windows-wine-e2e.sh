#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TMP="$(mktemp -d)"
RELAY_PID=""
CONNECTOR_PID=""
WINEPREFIX="${TMP}/wine"
export WINEPREFIX
export WINEDEBUG="-all"
cleanup() {
  if [[ -n "${CONNECTOR_PID}" ]]; then kill "${CONNECTOR_PID}" 2>/dev/null || true; fi
  if [[ -n "${RELAY_PID}" ]]; then kill "${RELAY_PID}" 2>/dev/null || true; fi
  wineserver -k 2>/dev/null || true
  rm -rf "${TMP}"
}
trap cleanup EXIT

cd "${ROOT}"
go build -mod=vendor -o bin/ego-relay ./cmd/ego-relay
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -mod=vendor -o "${TMP}/ego-relay.exe" ./cmd/ego-relay

mkdir -p "${TMP}/mock" "${TMP}/config"
cat > "${TMP}/mock/main.go" <<'EOF'
package main

import (
	"fmt"
	"io"
	"os"
	"strings"
)

func main() {
	input, _ := io.ReadAll(os.Stdin)
	fmt.Printf("WIN_MOCK_ARGS:%v\n", os.Args[1:])
	fmt.Printf("WIN_MOCK_STDIN:%s\n", input)
	fmt.Fprintln(os.Stderr, "WIN_MOCK_STDERR")
	if strings.Contains(string(input), "exit-seven") {
		os.Exit(7)
	}
}
EOF
(cd "${TMP}/mock" && go mod init winmock >/dev/null 2>&1 && CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -o "${TMP}/mock-ego-browser.exe" main.go)

cat > "${TMP}/config/relay.json" <<EOF
{"listen":"127.0.0.1:18802","data_dir":"${TMP}/data","job_timeout_seconds":30}
EOF
"${ROOT}/bin/ego-relay" serve --config "${TMP}/config/relay.json" >"${TMP}/relay.log" 2>&1 &
RELAY_PID=$!
for _ in $(seq 1 60); do
  if curl -fsS http://127.0.0.1:18802/healthz >/dev/null 2>&1; then break; fi
  sleep 0.1
done
curl -fsS http://127.0.0.1:18802/healthz >/dev/null

readarray -t CREDS < <(python3 - "${TMP}/data/bootstrap-secrets.json" <<'PY'
import json, sys
s = json.load(open(sys.argv[1]))
print(s["admin_token"])
print(s["agents"]["agent-home"])
print(s["browsers"]["browser-win"])
PY
)
ADMIN_TOKEN="${CREDS[0]}"
AGENT_TOKEN="${CREDS[1]}"
BROWSER_TOKEN="${CREDS[2]}"

WIN_TMP="$(winepath -w "${TMP}")"
WIN_TMP_JSON="${WIN_TMP//\\/\\\\}"
cat > "${TMP}/config/connector.json" <<EOF
{"relay_url":"http://127.0.0.1:18802","token":"${BROWSER_TOKEN}","ego_browser":"${WIN_TMP_JSON}\\\\mock-ego-browser.exe","file_root":"${WIN_TMP_JSON}\\\\files"}
EOF
timeout 60 wine64 "${TMP}/ego-relay.exe" connector --config "${WIN_TMP}\\config\\connector.json" >"${TMP}/connector.stdout" 2>"${TMP}/connector.stderr" &
CONNECTOR_PID=$!

for _ in $(seq 1 150); do
  if curl -fsS -H "Authorization: Bearer ${ADMIN_TOKEN}" http://127.0.0.1:18802/api/admin/state \
      | python3 -c 'import json,sys; d=json.load(sys.stdin); raise SystemExit(0 if any(b["online"] for b in d["browsers"]) else 1)' 2>/dev/null; then
    break
  fi
  sleep 0.2
done

cat > "${TMP}/config/agent.json" <<EOF
{"relay_url":"http://127.0.0.1:18802","token":"${AGENT_TOKEN}","timeout_seconds":30}
EOF
ln -s "${ROOT}/bin/ego-relay" "${TMP}/ego-browser"

set +e
OUT="$(EGO_RELAY_AGENT_CONFIG="${TMP}/config/agent.json" "${TMP}/ego-browser" nodejs <<'JS' 2>"${TMP}/agent.stderr"
console.log("hello from a Windows connector under Wine")
JS
)"
CODE=$?
set -e
if [[ "${CODE}" -ne 0 ]]; then
  echo "agent exit ${CODE}" >&2
  cat "${TMP}/agent.stderr" >&2
  cat "${TMP}/connector.stderr" >&2
  cat "${TMP}/relay.log" >&2
  exit 1
fi
grep -q 'WIN_MOCK_ARGS:\[nodejs\]' <<<"${OUT}"
grep -q 'hello from a Windows connector under Wine' <<<"${OUT}"
grep -q 'WIN_MOCK_STDERR' "${TMP}/agent.stderr"

set +e
EGO_RELAY_AGENT_CONFIG="${TMP}/config/agent.json" "${TMP}/ego-browser" nodejs <<'JS' >/dev/null 2>"${TMP}/agent-exit.stderr"
exit-seven
JS
EXIT_CODE=$?
set -e
if [[ "${EXIT_CODE}" -ne 7 ]]; then
  echo "expected exit 7, got ${EXIT_CODE}" >&2
  cat "${TMP}/agent-exit.stderr" >&2
  exit 1
fi

EXPECTED_ROOT="$(winepath -w "${TMP}/files" | tr '\\' '/')"
FILE_ROOT="$(EGO_RELAY_AGENT_CONFIG="${TMP}/config/agent.json" "${TMP}/ego-browser" file-root)"
if [[ "${FILE_ROOT}" != "${EXPECTED_ROOT}" ]]; then
  echo "unexpected Windows file root: ${FILE_ROOT} != ${EXPECTED_ROOT}" >&2
  exit 1
fi
head -c 400000 /dev/urandom > "${TMP}/wine-upload.bin"
REMOTE_PATH="$(EGO_RELAY_AGENT_CONFIG="${TMP}/config/agent.json" "${TMP}/ego-browser" put "${TMP}/wine-upload.bin")"
if [[ "${REMOTE_PATH}" != *"wine-upload.bin" ]]; then
  echo "unexpected Windows remote path: ${REMOTE_PATH}" >&2
  exit 1
fi
cmp "${TMP}/wine-upload.bin" "${TMP}/files/wine-upload.bin"
EGO_RELAY_AGENT_CONFIG="${TMP}/config/agent.json" "${TMP}/ego-browser" get "${REMOTE_PATH}" "${TMP}/wine-download.bin"
cmp "${TMP}/wine-upload.bin" "${TMP}/wine-download.bin"

echo "Windows binary + Wine e2e ok"
