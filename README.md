# Spend Guard

A spend-control service with three parts. First, an admin edits a spend policy in a browser and the next card transaction is decided under the new rules. Second, an expense waits durably for a manager, escalates to finance when nobody answers, and posts to the ledger exactly once. Third, every policy change, approval and escalation leaves an audit row.

Every decision records the policy version it used. The ledger, policy versions, decisions and audit log are append-only in PostgreSQL.

Built with Go (`net/http`, pgx, Temporal Go SDK), PostgreSQL 16, a Temporal dev server and React + TypeScript (Vite). Everything runs locally on synthetic data. It is not a production deployment.

## Run locally

Requires Go 1.26+, Node 22+, Python 3.9+, Docker, and a local PostgreSQL 16 server installation (`initdb`, `pg_ctl`). Each command:

- creates a fresh password-protected PostgreSQL cluster in the OS temp directory, listening only on `127.0.0.1`;
- starts a throwaway in-memory Temporal dev server (`temporalio/temporal` CLI 1.10.1, pinned by digest) on loopback ports;
- removes both when it exits.

```powershell
$env:PG_BIN = 'C:\Program Files\PostgreSQL\16\bin'   # omit if pg_ctl is on PATH
cd web; npm ci; npx playwright install chromium; npm run build; cd ..
python scripts\local.py up      # UI and API on http://127.0.0.1:8080, plus the expense worker
python scripts\local.py test    # Go unit tests, PostgreSQL and Temporal integration tests
python scripts\local.py e2e     # real-browser checks (Playwright, headless Chromium)
```

In `up`, an expense waits 48 hours for its manager and 24 more after escalation. Set `$env:APPROVAL_TIMEOUT = '1m'` (and `ESCALATION_TIMEOUT`) to watch escalation happen; the Temporal UI address is printed at startup.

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

## The expense workflow

```mermaid
flowchart LR
  S[Submit receipt] --> X[Extract fields] --> E[Evaluate policy]
  E -->|approved| P[Post to ledger]
  E -->|declined| D[Declined]
  E -->|needs approval| W{Manager signal?}
  W -->|approve| P
  W -->|reject| R[Rejected]
  W -->|48 h, no answer| F{Finance signal?}
  F -->|approve| P
  F -->|reject or 24 h| R
```

`POST /api/expenses` stores the receipt in PostgreSQL, then starts a Temporal workflow whose ID is the expense ID (duplicate IDs rejected), so resubmitting starts nothing new. Workflow input and history carry the expense ID and the extracted fields, never the receipt text. Each step is an activity that writes its result to the `expenses` row:

- *Extract* reads the receipt and stores merchant, date, currency and total.
- *Evaluate* looks the merchant up in a synthetic merchant directory for its category and records the decision once. A retry returns the recorded decision even if the policy changed in between.
- *Escalate* and *RecordApproval* move the status and write an audit row naming the actor.
- *Post* locks the row, inserts the ledger entry with idempotency key `expense:<id>` (`ON CONFLICT DO NOTHING`), reads back that key's entry and marks the expense posted, all in one transaction.

## What the tests prove

**Policy unit tests** (`go test ./policy`): limit boundaries (exactly at the limit approves, one cent over needs approval), blocked merchants beating every other rule, unknown and disallowed categories, foreign currency, the receipt threshold boundary, and policy validation.

**Workflow unit tests** (`go test ./expense`, Temporal's time-skipping test environment with stubbed activities): approved spend posts without waiting; declined spend never posts; a manager's approval at hour 3 posts at hour 3 without escalation; a manager's rejection never posts; silence escalates at exactly 48 h, and a finance approval at hour 50 posts; silence after escalation rejects at exactly 72 h, recorded as `system`, with no posting.

**API integration tests** (`local.py test`, each test on its own freshly created database):

1. *An edit changes the next decision.* A $40 meal is approved under version 1. The admin lowers the meals limit to $30, blocks the merchant and raises the receipt threshold to $50. The same merchant is then declined under version 2, another merchant's $40 meal needs approval with the reason "$40.00 exceeds the meals limit of $30.00" and no receipt flag, the ledger still holds only the first entry, and the audit row names the actor with the before and after policy.
2. *Concurrent edits from the same version allow one winner.* Eight simultaneous saves based on version 1 produce exactly one version 2 and seven `409 Conflict` responses. A `UNIQUE` constraint on the replaced version arbitrates, so no edit is silently lost.
3. *A retried transaction keeps its first decision.* Ten concurrent submissions of one transaction ID yield one `201 Created`, nine replays and one ledger row. After the admin tightens the policy, a replay still returns the original version 1 approval, and the same ID with a different amount is rejected with `409`.
4. *History is append-only.* `UPDATE`, `DELETE` and `TRUNCATE` on the ledger, policy versions, decisions and audit log are rejected by triggers.
5. Malformed input (zero amount, missing ID, lowercase currency code, unknown JSON field, uppercase category name, missing `X-Actor`) returns `400`.

**Workflow integration tests** (`local.py test`: real Temporal dev server, real PostgreSQL, the worker as a separate OS process, the API in process):

1. *Approval survives worker loss and escalates.* A $600 flight (travel limit $500) waits for approval with a 4-second approval timeout. The worker process is killed while the expense waits. Six seconds pass with no worker running, so the timeout expires inside Temporal and nothing executes. A new worker process starts, runs the escalation, and the expense turns `escalated`. Finance approves through the API, and the expense posts one $600.00 travel entry whose ID matches the workflow result. The audit trail reads `system expense.escalated; finance@example.test expense.approved`. Afterwards, resubmitting the same expense returns `202` and adds nothing, resubmitting the same ID with different content returns `409`, and approving a posted expense returns `409`.
2. *A retried posting writes one ledger entry.* The worker runs with `CRASH_AFTER_LEDGER_INSERT=1`, so it exits (status 3) right after the posting transaction commits and before Temporal learns the activity finished. At that point one ledger row exists and the workflow is still running. After the 10-second activity timeout, a new worker retries the posting. The workflow history shows the posting activity on attempt 2, the workflow returns the original entry's ID, and the ledger still holds exactly one $18.40 meals row.

These tests kill worker processes only. They do not simulate loss of the Temporal server (the dev server keeps history in memory), PostgreSQL crashes or power loss, network partitions, or a long-running production cluster. The point here is the durable wait; a separate project, Payout Replay, examines worker loss on both sides of a commit.

**Browser checks** (`local.py e2e`, headless Chromium against the real server, worker, database and Temporal):

1. A $40 meal is approved with "Receipt required" under policy v1. The admin then edits the limit, the blocked list and the receipt threshold on the policy page and saves version 2. On the transactions page the blocked merchant is declined, the new $30 limit sends a $40 meal to approval without a receipt flag, and the audit page shows one `policy.update` row by the acting admin and one card ledger entry.
2. A $478.80 hotel receipt (lodging limit $300) shows "Waiting for manager" with the over-limit reason and nothing posted. A manager approves it with a note, and the page shows "Posted", one $478.80 lodging ledger entry and the `expense.approved` audit line.

## Limits

- Local only, synthetic merchants, receipts and amounts; no card network.
- No authentication: the acting admin or approver is a self-asserted `X-Actor` header shown as "Acting as" in the UI.
- Limits are per transaction, not per period.
- One Temporal dev server with in-memory persistence; one worker process at a time in the tests.
