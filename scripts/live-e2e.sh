#!/usr/bin/env bash
set -euo pipefail

if ! python3 -c 'import websocket' >/dev/null 2>&1; then
  echo "skip live e2e: python3 module websocket-client is not installed" >&2
  exit 0
fi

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

mkdir -p "${TMP}/config"
cat > "${TMP}/config/relay.json" <<EOF
{"listen":"127.0.0.1:18804","data_dir":"${TMP}/data","job_timeout_seconds":30}
EOF
"${BIN}" serve --config "${TMP}/config/relay.json" >"${TMP}/relay.log" 2>&1 &
RELAY_PID=$!
for _ in $(seq 1 50); do
  if curl -fsS http://127.0.0.1:18804/healthz >/dev/null 2>&1; then break; fi
  sleep 0.1
done
curl -fsS http://127.0.0.1:18804/healthz >/dev/null

readarray -t CREDS < <(python3 - "${TMP}/data/bootstrap-secrets.json" <<'PY'
import json, sys
s = json.load(open(sys.argv[1]))
print(s["admin_token"])
print(s["browsers"]["browser-win"])
PY
)
ADMIN_TOKEN="${CREDS[0]}"
BROWSER_TOKEN="${CREDS[1]}"

cat > "${TMP}/config/connector.json" <<EOF
{"relay_url":"http://127.0.0.1:18804","token":"${BROWSER_TOKEN}","ego_browser":"${ROOT}/scripts/mock-live-ego-browser.py","file_root":"${TMP}/files","log_file":"${TMP}/connector.log"}
EOF
"${BIN}" connector --config "${TMP}/config/connector.json" >"${TMP}/connector.stdout" 2>"${TMP}/connector.stderr" &
CONNECTOR_PID=$!
for _ in $(seq 1 100); do
  if curl -fsS -H "Authorization: Bearer ${ADMIN_TOKEN}" http://127.0.0.1:18804/api/admin/state \
      | python3 -c 'import json,sys; d=json.load(sys.stdin); b=d["browsers"][0]; raise SystemExit(0 if b["online"] and "live" in (b.get("capabilities") or []) else 1)' 2>/dev/null; then
    break
  fi
  sleep 0.1
done
curl -fsS -H "Authorization: Bearer ${ADMIN_TOKEN}" http://127.0.0.1:18804/api/admin/state \
  | python3 -c 'import json,sys; d=json.load(sys.stdin); b=d["browsers"][0]; assert b["online"], d; assert "live" in b.get("capabilities", []), b; assert b.get("file_root"), b'

python3 "${ROOT}/scripts/live-test-client.py" "ws://127.0.0.1:18804/ws/viewer?browser=browser-win" "${ADMIN_TOKEN}"

curl -fsS -H "Authorization: Bearer ${ADMIN_TOKEN}" http://127.0.0.1:18804/api/admin/state \
  | python3 -c 'import json,sys; d=json.load(sys.stdin); assert any(j.get("kind") == "live" and j.get("status") == "ok" for j in d["recent"]), d; assert not d["running"], d; print("live viewer e2e ok")'
