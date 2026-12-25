#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BIN="${ROOT}/bin/ego-relay"
TMP="$(mktemp -d)"
RELAY_PID=""
PIDS=()
cleanup() {
  for pid in "${PIDS[@]}"; do kill "${pid}" 2>/dev/null || true; done
  if [[ -n "${RELAY_PID}" ]]; then kill "${RELAY_PID}" 2>/dev/null || true; fi
  rm -rf "${TMP}"
}
trap cleanup EXIT

cd "${ROOT}"
go build -mod=vendor -o "${BIN}" ./cmd/ego-relay

mkdir -p "${TMP}/bin" "${TMP}/config"
cat > "${TMP}/config/relay.json" <<EOF
{"listen":"127.0.0.1:18803","data_dir":"${TMP}/data","job_timeout_seconds":30}
EOF
"${BIN}" serve --config "${TMP}/config/relay.json" >"${TMP}/relay.log" 2>&1 &
RELAY_PID=$!
for _ in $(seq 1 60); do
  if curl -fsS http://127.0.0.1:18803/healthz >/dev/null 2>&1; then break; fi
  sleep 0.1
done
curl -fsS http://127.0.0.1:18803/healthz >/dev/null

readarray -t CREDS < <(python3 - "${TMP}/data/bootstrap-secrets.json" <<'PY'
import json, sys
s = json.load(open(sys.argv[1]))
print(s["admin_token"])
print(s["agents"]["agent-home"])
print(s["browsers"]["browser-win"])
PY
)
ADMIN="${CREDS[0]}"
AGENT1="${CREDS[1]}"
BROWSER1="${CREDS[2]}"

api() { curl -fsS -H "Authorization: Bearer ${ADMIN}" "$@"; }
api -X POST -H 'Content-Type: application/json' -d '{"id":"agent-2"}' http://127.0.0.1:18803/api/admin/agents > "${TMP}/agent2.json"
api -X POST -H 'Content-Type: application/json' -d '{"id":"browser-2"}' http://127.0.0.1:18803/api/admin/browsers > "${TMP}/browser2.json"
AGENT2="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["token"])' "${TMP}/agent2.json")"
BROWSER2="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["token"])' "${TMP}/browser2.json")"
api -X POST -H 'Content-Type: application/json' -d '{"agent_id":"agent-2","browser_id":"browser-2"}' http://127.0.0.1:18803/api/admin/routes >/dev/null

make_mock() {
  local marker="$1" path="$2"
  cat > "${path}" <<EOF
#!/bin/sh
input="\$(cat)"
printf 'MOCK_${marker}:%s\\n' "\${input}"
EOF
  chmod +x "${path}"
}
make_mock A "${TMP}/bin/mock-a"
make_mock B "${TMP}/bin/mock-b"

cat > "${TMP}/config/connector1.json" <<EOF
{"relay_url":"http://127.0.0.1:18803","token":"${BROWSER1}","ego_browser":"${TMP}/bin/mock-a"}
EOF
cat > "${TMP}/config/connector2.json" <<EOF
{"relay_url":"http://127.0.0.1:18803","token":"${BROWSER2}","ego_browser":"${TMP}/bin/mock-b"}
EOF
"${BIN}" connector --config "${TMP}/config/connector1.json" >"${TMP}/c1.log" 2>&1 & PIDS+=($!)
"${BIN}" connector --config "${TMP}/config/connector2.json" >"${TMP}/c2.log" 2>&1 & PIDS+=($!)

cat > "${TMP}/config/agent1.json" <<EOF
{"relay_url":"http://127.0.0.1:18803","token":"${AGENT1}","timeout_seconds":30}
EOF
cat > "${TMP}/config/agent2.json" <<EOF
{"relay_url":"http://127.0.0.1:18803","token":"${AGENT2}","timeout_seconds":30}
EOF
ln -s "${BIN}" "${TMP}/bin/ego-browser"

for _ in $(seq 1 80); do
  states="$(api http://127.0.0.1:18803/api/admin/state)"
  if python3 -c 'import json,sys; d=json.loads(sys.argv[1]); raise SystemExit(0 if all(b["online"] for b in d["browsers"]) else 1)' "${states}" 2>/dev/null; then
    break
  fi
  sleep 0.1
done

run_agent() {
  local cfg="$1" marker="$2"
  local out
  out="$(EGO_RELAY_AGENT_CONFIG="${cfg}" "${TMP}/bin/ego-browser" nodejs <<<"ping-${marker}")"
  grep -q "MOCK_${marker}:ping-${marker}" <<<"${out}" || {
    echo "unexpected output for ${cfg}: ${out}" >&2
    exit 1
  }
}

run_agent "${TMP}/config/agent1.json" A
run_agent "${TMP}/config/agent2.json" B

api -X POST -H 'Content-Type: application/json' -d '{"agent_id":"agent-2","browser_id":"browser-win"}' http://127.0.0.1:18803/api/admin/routes >/dev/null
run_agent "${TMP}/config/agent2.json" A

out="$(api http://127.0.0.1:18803/api/admin/state)"
python3 -c 'import json,sys; d=json.loads(sys.argv[1]); assert d["routes"]["agent-2"] == "browser-win", d["routes"]; print("agents", len(d["agents"]), "browsers", len(d["browsers"]), "jobs", len(d["recent"]))' "${out}"

echo "multi-route e2e ok"
