#!/usr/bin/env bash
# Deploys to the current kubectl context in a namespace of its own, with throwaway PostgreSQL and Temporal, and checks
# that an expense waiting for a manager survives a rolling restart of every pod and that no request fails during it.
# Needs the spend-guard image to be available to the cluster.
set -euo pipefail
cd "$(dirname "$0")/.."
ns=spend-guard-smoke
k() { kubectl -n "$ns" "$@"; }
kubectl create namespace "$ns"
trap 'kubectl delete namespace "$ns" --wait=false >/dev/null' EXIT
fail() {
  echo "FAIL: $*" >&2
  k get pods >&2
  k logs -l app=spend-guard --tail 10 --prefix >&2 || true
  exit 1
}
# RATE_LIMIT=0 because one person sends all the requests below.
k create secret generic spend-guard --from-literal=TEMPORAL_ADDRESS=temporal:7233 --from-literal=RATE_LIMIT=0 \
  --from-literal=DATABASE_URL='postgres://spend_guard:test-only@postgres:5432/spend_guard?sslmode=disable'
k apply -f deploy/k8s/dev-dependencies.yaml -f deploy/k8s/spend-guard.yaml
ready() { for d in postgres temporal spend-guard-server spend-guard-worker; do k rollout status "deployment/$d" --timeout=180s >/dev/null || return 1; done; }
ready || fail "the deployments did not become ready"

person() { k exec deployment/spend-guard-server -c server -- /app/person -id "$1@example.test" -roles "$2" -ttl 1h; }
dana=$(person dana "") manager=$(person manager approver)
# call TOKEN PATH [BODY] goes through the Service, from a pod that is not restarted, and prints the reply.
call() {
  k exec deployment/postgres -- wget -q -T 5 -O - --header "Authorization: Bearer $1" \
    --header 'Content-Type: application/json' ${3:+--post-data "$3"} "http://spend-guard$2"
}
status() { call "$dana" /api/expenses/trip-1 | grep -o '"status":"[a-z_]*"' | head -1; }
becomes() {
  for _ in $(seq 60); do [ "$(status)" = "\"status\":\"$1\"" ] && return; sleep 0.5; done
  fail "the expense is $(status), want $1"
}
call "$dana" /api/expenses '{"id":"trip-1","receiptText":"Skyline Hotels\nDate: 2026-07-02\nTotal: $612.40"}' >/dev/null || fail "submit"
becomes needs_approval

# One request after another through the Service while both deployments are replaced.
k exec deployment/postgres -- sh -c "rm -f /tmp/stop; ok=0; bad=0
  until [ -e /tmp/stop ]; do
    if wget -q -T 5 -O /dev/null --header 'Authorization: Bearer $dana' http://spend-guard/api/me; then ok=\$((ok+1)); else bad=\$((bad+1)); fi
  done; echo \$ok \$bad" >/tmp/spend-guard-requests.$$ &
requests=$!
k rollout restart deployment/spend-guard-server deployment/spend-guard-worker >/dev/null
ready || fail "the rollout did not finish"
sleep 6 # the last old server is still in its preStop delay
k exec deployment/postgres -- touch /tmp/stop
wait "$requests"
read -r ok bad </tmp/spend-guard-requests.$$
rm -f /tmp/spend-guard-requests.$$
[ "$bad" = 0 ] && [ "$ok" -gt 100 ] || fail "$bad of $((ok + bad)) requests failed during the rollout"

call "$manager" /api/expenses/trip-1/approval '{"approved":true,"note":"client visit"}' >/dev/null || fail "approve"
becomes posted
echo "PASS: $ok requests and no failure while every pod was replaced; the waiting expense was approved and posted"
