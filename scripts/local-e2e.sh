#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BIN="${ROOT}/bin/ego-relay"
TMP="$(mktemp -d)"
RELAY_PID=""
CONNECTOR_PID=""
cleanup() {
  if [[ -n "${CONNECTOR_PID}" ]]; then kill "${CONNECTOR_PID}" 2>/dev/null || true; fi
  if [[ -n "${RELAY_PID}" ]]; then kill "${RELAY_PID}" 2>/dev/null || true; fi
  rm -rf "${TMP}"
}
trap cleanup EXIT

cd "${ROOT}"
go build -mod=vendor -o "${BIN}" ./cmd/ego-relay

mkdir -p "${TMP}/bin" "${TMP}/config"
cat > "${TMP}/config/relay.json" <<EOF
{"listen":"127.0.0.1:18801","data_dir":"${TMP}/data","public_url":"http://127.0.0.1:18801","job_timeout_seconds":30}
EOF

"${BIN}" serve --config "${TMP}/config/relay.json" >"${TMP}/relay.log" 2>&1 &
RELAY_PID=$!
for _ in $(seq 1 50); do
  if curl -fsS http://127.0.0.1:18801/healthz >/dev/null 2>&1; then break; fi
  sleep 0.1
done
curl -fsS http://127.0.0.1:18801/healthz >/dev/null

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

cat > "${TMP}/bin/mock-ego-browser" <<'EOF'
#!/bin/sh
input="$(cat)"
printf 'MOCK_ARGS:%s\n' "$*"
printf 'MOCK_STDIN:%s\n' "$input"
printf 'MOCK_STDERR\n' >&2
case "$input" in
  *exit-seven*) exit 7 ;;
  *sleep-ten*) sleep 10 ;;
esac
exit 0
EOF
chmod +x "${TMP}/bin/mock-ego-browser"

cat > "${TMP}/config/connector.json" <<EOF
{"relay_url":"http://127.0.0.1:18801","token":"${BROWSER_TOKEN}","ego_browser":"${TMP}/bin/mock-ego-browser","log_file":"${TMP}/connector.log","file_root":"${TMP}/files"}
EOF
"${BIN}" connector --config "${TMP}/config/connector.json" >"${TMP}/connector.stderr" 2>&1 &
CONNECTOR_PID=$!

for _ in $(seq 1 50); do
  if curl -fsS -H "Authorization: Bearer ${ADMIN_TOKEN}" http://127.0.0.1:18801/api/admin/state \
      | python3 -c 'import json,sys; d=json.load(sys.stdin); raise SystemExit(0 if any(b["online"] for b in d["browsers"]) else 1)' ; then
    break
  fi
  sleep 0.1
done
curl -fsS -H "Authorization: Bearer ${ADMIN_TOKEN}" http://127.0.0.1:18801/api/admin/state > "${TMP}/state.json"

cat > "${TMP}/config/agent.json" <<EOF
{"relay_url":"http://127.0.0.1:18801","token":"${AGENT_TOKEN}","timeout_seconds":30}
EOF
ln -s "${BIN}" "${TMP}/bin/ego-browser"

set +e
OUT="$(EGO_RELAY_AGENT_CONFIG="${TMP}/config/agent.json" "${TMP}/bin/ego-browser" nodejs <<'JS' 2>"${TMP}/agent.stderr"
console.log("hello through relay")
JS
)"
CODE=$?
set -e

printf '%s\n' "${OUT}"
if [[ "${CODE}" -ne 0 ]]; then
  echo "expected exit 0, got ${CODE}" >&2
  cat "${TMP}/agent.stderr" >&2
  cat "${TMP}/relay.log" >&2
  cat "${TMP}/connector.log" >&2
  exit 1
fi
if ! grep -q 'MOCK_ARGS:nodejs' <<<"${OUT}"; then
  echo "mock did not receive nodejs argv" >&2
  exit 1
fi
if ! grep -q 'hello through relay' <<<"${OUT}"; then
  echo "mock did not receive stdin" >&2
  exit 1
fi
if ! grep -q 'MOCK_STDERR' "${TMP}/agent.stderr"; then
  echo "stderr did not stream back" >&2
  exit 1
fi

SKILL_OUT="$(timeout 5 env EGO_RELAY_AGENT_CONFIG="${TMP}/config/agent.json" "${TMP}/bin/ego-browser" skill < /dev/zero)"
grep -q 'MOCK_ARGS:skill' <<<"${SKILL_OUT}"

set +e
EGO_RELAY_AGENT_CONFIG="${TMP}/config/agent.json" "${TMP}/bin/ego-browser" nodejs <<'JS' >/dev/null 2>"${TMP}/agent-exit.stderr"
exit-seven
JS
EXIT_CODE=$?
set -e
if [[ "${EXIT_CODE}" -ne 7 ]]; then
  echo "expected remote exit 7, got ${EXIT_CODE}" >&2
  cat "${TMP}/agent-exit.stderr" >&2
  exit 1
fi

cat > "${TMP}/config/agent-timeout.json" <<EOF
{"relay_url":"http://127.0.0.1:18801","token":"${AGENT_TOKEN}","timeout_seconds":1}
EOF
set +e
EGO_RELAY_AGENT_CONFIG="${TMP}/config/agent-timeout.json" "${TMP}/bin/ego-browser" nodejs <<'JS' >/dev/null 2>"${TMP}/agent-timeout.stderr"
sleep-ten
JS
TIMEOUT_CODE=$?
set -e
if [[ "${TIMEOUT_CODE}" -ne 1 ]] || ! grep -q 'timed out' "${TMP}/agent-timeout.stderr"; then
  echo "expected relay timeout, code=${TIMEOUT_CODE}" >&2
  cat "${TMP}/agent-timeout.stderr" >&2
  exit 1
fi

FILE_ROOT="$(env EGO_RELAY_AGENT_CONFIG="${TMP}/config/agent.json" "${TMP}/bin/ego-browser" file-root)"
if [[ "${FILE_ROOT}" != "${TMP}/files" ]]; then
  echo "unexpected file root: ${FILE_ROOT}" >&2
  exit 1
fi

head -c 600000 /dev/urandom > "${TMP}/upload.bin"
REMOTE_PATH="$(env EGO_RELAY_AGENT_CONFIG="${TMP}/config/agent.json" "${TMP}/bin/ego-browser" put "${TMP}/upload.bin" sub/upload.bin)"
if [[ "${REMOTE_PATH}" != "${TMP}/files/sub/upload.bin" ]]; then
  echo "unexpected remote path: ${REMOTE_PATH}" >&2
  exit 1
fi
cmp "${TMP}/upload.bin" "${REMOTE_PATH}"

GET_OUT="$(env EGO_RELAY_AGENT_CONFIG="${TMP}/config/agent.json" "${TMP}/bin/ego-browser" get "${REMOTE_PATH}" "${TMP}/download.bin")"
cmp "${TMP}/upload.bin" "${TMP}/download.bin"

env EGO_RELAY_AGENT_CONFIG="${TMP}/config/agent.json" "${TMP}/bin/ego-browser" get "sub/upload.bin" - > "${TMP}/download-stdout.bin"
cmp "${TMP}/upload.bin" "${TMP}/download-stdout.bin"

set +e
env EGO_RELAY_AGENT_CONFIG="${TMP}/config/agent.json" "${TMP}/bin/ego-browser" get "../outside" "${TMP}/outside.bin" >/dev/null 2>"${TMP}/outside.stderr"
OUTSIDE_CODE=$?
set -e
if [[ "${OUTSIDE_CODE}" -eq 0 ]] || [[ -e "${TMP}/outside.bin" ]]; then
  echo "path traversal was not rejected" >&2
  cat "${TMP}/outside.stderr" >&2
  exit 1
fi

curl -fsS -H "Authorization: Bearer ${ADMIN_TOKEN}" http://127.0.0.1:18801/api/admin/state \
  | python3 -c 'import json,sys; d=json.load(sys.stdin); assert d["browsers"][0]["online"], d; assert len(d["recent"]) >= 6, d; print("recent jobs:", len(d["recent"]), "browser:", d["browsers"][0]["id"])'

echo "local e2e ok"
