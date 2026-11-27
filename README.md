# Spend Guard

A spend-control service: an admin edits a spend policy in a browser, and the next card transaction is decided under the new rules. Every decision records the policy version it used, approved spend posts to an append-only ledger exactly once per transaction ID, and every policy change leaves an audit row with the before and after.

Built with Go (`net/http`, pgx), PostgreSQL 16 and React + TypeScript (Vite). Everything runs locally on synthetic data. It is not a production deployment.

## Run locally

Requires Go 1.25+, Node 22+, Python 3.9+ and a local PostgreSQL 16 server installation (`initdb`, `pg_ctl`). Each command creates a fresh password-protected cluster in the OS temp directory, listens only on `127.0.0.1`, and removes the cluster when it exits.

```powershell
$env:PG_BIN = 'C:\Program Files\PostgreSQL\16\bin'   # omit if pg_ctl is on PATH
cd web; npm ci; npx playwright install chromium; npm run build; cd ..
python scripts\local.py up      # UI and API on http://127.0.0.1:8080
python scripts\local.py test    # Go unit + PostgreSQL integration tests
python scripts\local.py e2e     # real-browser check (Playwright, headless Chromium)
```

`local.py` builds with `-trimpath`. On the Windows machine this was developed on, Microsoft Defender's machine-learning heuristic flagged the default build of the server as a false positive; the `-trimpath` build was not flagged.

## How a decision is made

`policy.Evaluate` applies every rule and keeps the most severe outcome, with one reason per rule that fired:

| Rule | Outcome |
| --- | --- |
| Merchant on the blocked list (case and surrounding spaces ignored) | declined |
| Category has no limit configured | declined |
| Merchant category unknown | needs approval |
| Currency other than USD (limits are in USD) | needs approval |
| Amount above the category's per-transaction limit | needs approval |
| Amount at or above the receipt threshold | adds "receipt required" |

`POST /api/transactions` reads the current policy, evaluates, stores the decision with its policy version, and for an approved spend inserts the ledger entry, all in one PostgreSQL transaction. The transaction ID is the idempotency key.

## What the tests prove

**Policy unit tests** (`go test ./policy`): limit boundaries (exactly at the limit approves, one cent over needs approval), blocked merchants beating every other rule, unknown and disallowed categories, foreign currency, the receipt threshold boundary, and policy validation.

**API integration tests** (`local.py test`, each test on its own freshly created database):

1. *An edit changes the next decision.* A $40 meal is approved under version 1. The admin lowers the meals limit to $30, blocks the merchant and raises the receipt threshold to $50. The same merchant is then declined under version 2, another merchant's $40 meal needs approval with the reason "$40.00 exceeds the meals limit of $30.00" and no receipt flag, the ledger still holds only the first entry, and the audit row names the actor with the before and after policy.
2. *Concurrent edits from the same version allow one winner.* Eight simultaneous saves based on version 1 produce exactly one version 2 and seven `409 Conflict` responses. A `UNIQUE` constraint on the replaced version arbitrates, so no edit is silently lost.
3. *A retried transaction keeps its first decision.* Ten concurrent submissions of one transaction ID yield one `201 Created`, nine replays and one ledger row. After the admin tightens the policy, a replay still returns the original version 1 approval, and the same ID with a different amount is rejected with `409`.
4. *History is append-only.* `UPDATE`, `DELETE` and `TRUNCATE` on the ledger, policy versions, decisions and audit log are rejected by triggers.
5. Malformed input (zero amount, missing ID, lowercase currency code, unknown JSON field, uppercase category name, missing `X-Actor`) returns `400`.

**Browser check** (`local.py e2e`): in headless Chromium against the real server and database, a $40 meal is approved with "Receipt required" under policy v1. The admin then edits the limit, the blocked list and the receipt threshold on the policy page and saves version 2. On the transactions page the blocked merchant is declined, the new $30 limit sends a $40 meal to approval without a receipt flag, and the audit page shows one `policy.update` row by the acting admin and one card ledger entry.

## Limits

- Local only, synthetic merchants and amounts, no card network.
- No authentication: the acting admin is a self-asserted `X-Actor` header shown as "Acting as" in the UI.
- Limits are per transaction, not per period.
