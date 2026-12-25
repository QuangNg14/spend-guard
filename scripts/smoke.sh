#!/usr/bin/env bash
# Runs the image with real PostgreSQL, Temporal, Jaeger, Prometheus and Grafana containers, and checks sign-in,
# separation of duties, a worker lost while an expense waits, tracing, metrics, the dashboard, recovery from a backup
# after both databases are gone, and a clean stop.
# Build the image first: docker build -t spend-guard .
set -euo pipefail
cd "$(dirname "$0")/.."
# A project of its own, so cleaning up never touches a stack you started.
export COMPOSE_PROJECT_NAME=spend-guard-smoke POSTGRES_PASSWORD=smoke-test-only
reply_file=$(mktemp)
backup_dir=$(mktemp -d)
trap 'rm -rf "$reply_file" "$backup_dir"; docker compose down -v --timeout 5 >/dev/null 2>&1' EXIT

fail() {
  echo "FAIL: $*" >&2
  docker compose logs --tail 15 server worker >&2
  exit 1
}
person() { docker compose exec -T server /app/person -id "$1@example.test" -roles "$2" -ttl 1h; }
# call TOKEN METHOD PATH [BODY] prints the status code and leaves the reply in $reply_file.
call() {
  curl -sS -m 10 -o "$reply_file" -w '%{http_code}' -X "$2" "http://127.0.0.1:8080$3" \
    -H "Authorization: Bearer $1" -H 'Content-Type: application/json' ${4:+-d "$4"}
}
# eventually SECONDS COMMAND... retries until the command succeeds.
eventually() {
  local deadline=$((SECONDS + $1))
  shift
  until "$@"; do
    [ $SECONDS -lt $deadline ] || return 1
    sleep 0.5
  done
}

started=$(date -u +%Y-%m-%dT%H:%M:%SZ)
docker compose up -d --quiet-pull --no-build
eventually 60 curl -fsS -o /dev/null http://127.0.0.1:8080/ 2>/dev/null || fail "the server did not start"
dana=$(person dana "") manager=$(person manager approver) finance=$(person finance finance)

[ "$(call wrong GET /api/expenses)" = 401 ] || fail "an unknown token was accepted"
receipt='{"id":"trip-1","receiptText":"Skyline Hotels\nDate: 2026-07-02\nTotal: $612.40"}'
[ "$(call "$dana" POST /api/expenses "$receipt")" = 202 ] || fail "submit: $(cat "$reply_file")"
is() { call "$dana" GET /api/expenses/trip-1 >/dev/null && grep -q "\"status\":\"$1\"" "$reply_file"; }
eventually 30 is needs_approval || fail "expected needs_approval: $(cat "$reply_file")"
yes='{"approved":true,"note":"client visit"}'
[ "$(call "$dana" POST /api/expenses/trip-1/approval "$yes")" = 403 ] || fail "an employee approved their own expense"

# The approval arrives while no worker is running. Temporal holds it until one is back.
docker compose kill worker 2>/dev/null
[ "$(call "$manager" POST /api/expenses/trip-1/approval "$yes")" = 202 ] || fail "approval: $(cat "$reply_file")"
docker compose start worker 2>/dev/null
eventually 60 is posted || fail "expected posted: $(cat "$reply_file")"
call "$finance" GET /api/ledger >/dev/null
[ "$(grep -o '"amountCents":61240' "$reply_file" | wc -l)" = 1 ] || fail "expected one ledger entry: $(cat "$reply_file")"
echo "expense approved by someone else and posted once, across a lost worker"

one_trace() {
  curl -fsS -G http://127.0.0.1:16686/api/v3/traces -d query.service_name=spend-guard-server -d query.search_depth=100 \
    -d "query.start_time_min=$started" -d "query.start_time_max=$(date -u +%Y-%m-%dT%H:%M:%SZ)" 2>/dev/null |
    grep -q '"name":"RunActivity:Post"'
}
metrics_up() {
  curl -fsS -G http://127.0.0.1:9090/api/v1/query -d 'query=sum(up{job="spend-guard"})' 2>/dev/null | grep -q '"2"'
}
eventually 30 one_trace || fail "no trace from the HTTP request to the worker's ledger posting"
eventually 30 metrics_up || fail "Prometheus cannot reach the server or the worker"
dashboard() { curl -fsS http://127.0.0.1:3000/api/dashboards/uid/spend-guard 2>/dev/null | grep -q '"title":"Spend Guard"'; }
eventually 30 dashboard || fail "Grafana has no Spend Guard dashboard"
echo "one trace covers the HTTP request and the worker's ledger posting; both metrics targets are up"

# Both databases are lost while one expense waits for a manager. The tokens, the ledger and that expense come back.
second='{"id":"trip-2","receiptText":"Skyline Hotels\nDate: 2026-07-09\nTotal: $701.00"}'
[ "$(call "$dana" POST /api/expenses "$second")" = 202 ] || fail "submit: $(cat "$reply_file")"
status_of() { call "$dana" GET "/api/expenses/$1" >/dev/null && grep -q "\"status\":\"$2\"" "$reply_file"; }
eventually 30 status_of trip-2 needs_approval || fail "expected needs_approval: $(cat "$reply_file")"
scripts/backup.sh "$backup_dir/spend-guard.dump"
if scripts/restore.sh "$backup_dir/spend-guard.dump" 2>/dev/null; then fail "restored over a running system"; fi
docker compose down -v --timeout 5 2>/dev/null
scripts/restore.sh "$backup_dir/spend-guard.dump" 2>/dev/null || fail "restore"
approve_second() { [ "$(call "$manager" POST /api/expenses/trip-2/approval "$yes" 2>/dev/null)" = 202 ]; }
eventually 60 approve_second || fail "approval after the restore: $(cat "$reply_file")"
eventually 60 status_of trip-2 posted || fail "expected posted: $(cat "$reply_file")"
call "$finance" GET /api/ledger >/dev/null
[ "$(grep -o '"amountCents":[0-9]*' "$reply_file" | sort | tr '\n' ' ')" = '"amountCents":61240 "amountCents":70100 ' ] ||
  fail "expected both ledger entries once: $(cat "$reply_file")"
echo "after losing PostgreSQL and Temporal, the backup alone restored the ledger and finished the waiting expense"

docker compose stop server worker 2>/dev/null
for s in server worker; do
  code=$(docker inspect -f '{{.State.ExitCode}}' "$(docker compose ps -aq $s)")
  [ "$code" = 0 ] || fail "$s exited with $code after SIGTERM"
done
echo "server and worker exit cleanly on SIGTERM"
