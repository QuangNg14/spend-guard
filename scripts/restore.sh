#!/usr/bin/env bash
# Loads a copy made by backup.sh into an empty Compose stack and starts it. It never overwrites data: remove the old
# volumes yourself first, once you are sure, with docker compose down -v. Temporal must start empty as well, since a
# newer one would still hold finished workflows for expenses that the copy says are unfinished.
set -euo pipefail
file=${1:?usage: restore.sh FILE}
file=$(cd "$(dirname "$file")" && pwd)/$(basename "$file")
[ -r "$file" ] || { echo "cannot read $file" >&2; exit 1; }
cd "$(dirname "$0")/.."
if [ -n "$(docker compose ps -q server worker)" ]; then
  echo "the server or a worker is running" >&2
  exit 1
fi
docker compose up -d --wait postgres temporal
sql() { docker compose exec -T postgres psql -U spend_guard -d spend_guard -XAtc "$1"; }
[ "$(sql "SELECT count(*) FROM pg_tables WHERE schemaname = 'public'")" = 0 ] ||
  { echo "the database is not empty" >&2; exit 1; }
docker compose exec -T temporal temporal workflow count | grep -qx 'Total: 0' ||
  { echo "Temporal is not empty" >&2; exit 1; }
docker compose exec -T postgres pg_restore -U spend_guard -d spend_guard --single-transaction --exit-on-error <"$file"
echo "restored $(sql 'SELECT count(*) FROM ledger_entries') ledger entries and $(sql 'SELECT count(*) FROM expenses') expenses"
docker compose up -d --no-build
