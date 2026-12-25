#!/usr/bin/env bash
# Writes one consistent copy of the Compose database to FILE, while the system runs. Everything the system must not
# lose is in PostgreSQL: a new Temporal continues each unfinished expense from the status recorded there.
# With managed PostgreSQL, use its own point-in-time recovery instead.
set -euo pipefail
file=${1:?usage: backup.sh FILE}
[ ! -e "$file" ] || { echo "$file exists; choose another name" >&2; exit 1; }
file=$(cd "$(dirname "$file")" && pwd)/$(basename "$file")
cd "$(dirname "$0")/.."
trap 'rm -f "$file.partial"' EXIT
umask 077 # it holds receipts and token hashes
docker compose exec -T postgres pg_dump -U spend_guard -d spend_guard --format=custom >"$file.partial"
docker compose exec -T postgres pg_restore --list <"$file.partial" | grep -q 'TABLE DATA public ledger_entries' ||
  { echo "the copy has no ledger in it" >&2; exit 1; }
mv "$file.partial" "$file"
echo "wrote $file"
