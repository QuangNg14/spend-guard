#!/usr/bin/env bash
# Starts the public demo with new sample data, deleting whatever visitors left. Run it again to reset the demo.
#   DOMAIN=spend.example.com POSTGRES_PASSWORD=... scripts/demo.sh     # both can come from .env instead
# Build the image first: docker build -t spend-guard .
set -euo pipefail
cd "$(dirname "$0")/.."
# A project of its own, so a reset never touches another stack on this machine.
export COMPOSE_PROJECT_NAME=spend-guard-demo COMPOSE_FILE=compose.yaml:compose.public.yaml:compose.demo.yaml
app=http://127.0.0.1:8080

person() { docker compose exec -T server /app/person -id "$1@example.test" -roles "$2" -ttl 720h; }
# call TOKEN METHOD PATH BODY prints the reply and fails on an error status.
call() {
  curl -fsS -m 10 -X "$2" "$app$3" -H "Authorization: Bearer $1" -H 'Content-Type: application/json' -d "$4"
  echo
}
spend() { call "$admin" POST /api/transactions "{\"id\":\"$1\",\"merchant\":\"$2\",\"category\":\"$3\",\"amountCents\":$4,\"currency\":\"USD\"}"; }
receipt() { call "$1" POST /api/expenses "{\"id\":\"$2\",\"receiptText\":\"$3\nDate: $(date -u +%F)\nTotal: \$$4\nVISA ****4242\"}"; }
# reached ID STATUS waits until an expense has that status.
reached() {
  for _ in $(seq 60); do
    curl -fsS -m 10 "$app/api/expenses/$1" -H "Authorization: Bearer $manager" | grep -q "\"status\":\"$2\"" && return
    sleep 0.5
  done
  echo "expense $1 did not become $2" >&2
  return 1
}

# The proxy stays up and keeps its certificate; only the app and both databases start over.
docker compose rm -sf server worker postgres temporal
docker volume rm -f spend-guard-demo_postgres spend-guard-demo_temporal
mkdir -p demo
docker compose up -d --no-build --remove-orphans
for _ in $(seq 120); do
  curl -fsS -m 5 -o /dev/null "$app/" 2>/dev/null && break
  sleep 0.5
done

admin=$(person avery admin) manager=$(person sam approver,operator)
dana=$(person dana "") lee=$(person lee "")
{
  call "$admin" PUT /api/policy '{"baseVersion":1,"categoryLimits":{"meals":7500,"travel":50000,"lodging":30000,"software":20000,"office":15000},
    "monthlyBudgets":{"meals":60000,"travel":200000,"lodging":150000,"software":50000,"office":40000},
    "blockedMerchants":["Lucky Slots Casino"],"receiptRequiredCents":2500}'
  spend card-1 "Northline Rail" travel 18450
  spend card-2 "CloudNest Software" software 19900
  spend card-3 "PixelForge Tools" software 14900
  spend card-4 "Paper & Pine Supply" office 8640
  spend card-5 "Harbor Deli" meals 5325
  spend card-6 "Lucky Slots Casino" gambling 12000 # blocked
  spend card-7 "CloudNest Software" software 18900 # more than the budget has left
  receipt "$lee" lee-1 "Saffron Table" 42.10
  receipt "$dana" dana-1 "Skyline Air" 612.40
  reached lee-1 posted
  reached dana-1 needs_approval
  call "$manager" POST /api/expenses/dana-1/approval '{"approved":true,"note":"Client visit, agreed in advance"}'
  reached dana-1 posted
  receipt "$lee" lee-2 "Harborview Inn" 478.80
  receipt "$dana" dana-2 "Blue Fern Cafe" 96.20
  reached lee-2 needs_approval
  reached dana-2 needs_approval
} >/dev/null

# Written last and in one step, so nobody signs in to a half-filled demo.
cat >demo/demo.json.new <<JSON
[
  {"name": "a manager", "does": "approve or reject the expenses that are waiting", "token": "$manager"},
  {"name": "an employee", "does": "submit a receipt and watch the policy decide", "token": "$dana"},
  {"name": "an admin", "does": "change limits and budgets, test card spends, read the ledger", "token": "$admin"}
]
JSON
chmod 644 demo/demo.json.new
mv demo/demo.json.new demo/demo.json
echo "the demo is ready with new sample data"
