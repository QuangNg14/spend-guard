# What the tests prove

**Policy unit tests** (`go test ./policy`): limit boundaries (exactly at the limit approves, one cent over needs approval), blocked merchants beating every other rule, unknown and disallowed categories, foreign currency, a spend flagged for review, missing merchant, currency or total giving `needs_receipt`, the receipt threshold boundary, and policy validation.

**Workflow unit tests** (`go test ./expense`, Temporal's time-skipping test environment with stubbed activities): approved spend posts without waiting; declined spend never posts; a manager's approval at hour 3 posts at hour 3 without escalation; a manager's rejection never posts; silence escalates at exactly 48 h, and a finance approval at hour 50 posts; silence after escalation rejects at exactly 72 h, recorded as `system`, with no posting; an unreadable receipt ends in `needs_receipt` without posting; an extractor that keeps failing is tried three times and the expense then ends in `needs_receipt`; a refused state change and a check-constraint violation become non-retryable, while a connection error stays retryable.

**Evaluation unit tests** (`go test ./eval ./receipt`): the committed cases match the generator; the agent's tool loop, run against a scripted model, sends the directory and policy results back to the model, and its recorded conversation replays to the same fields, two calls and token counts, but is refused once the receipt text or the seed changes; scoring keeps routing apart from ledger fields: a wrong amount on an over-limit expense routes right but would post wrong, a declined spend has no ledger fields, an unknown merchant posts to `uncategorized`, and a review flag changes the route but changes the end state only when the expense should have auto-posted; the printed-total check recognises `539.00`, `1.234,50` and `1,050.25` but not `total_cents 450`, and replaces an unprinted $450.00 with the printed $603.68 and a review reason.

**API integration tests** (`local.py test`, each test on its own freshly created database):

1. *An edit changes the next decision.* A $40 meal is approved under version 1. The admin lowers the meals limit to $30, blocks the merchant and raises the receipt threshold to $50. The same merchant is then declined under version 2, another merchant's $40 meal needs approval with the reason "$40.00 exceeds the meals limit of $30.00" and no receipt flag, the ledger still holds only the first entry, and the audit row names the actor with the before and after policy.
2. *Concurrent edits from the same version allow one winner.* Eight simultaneous saves based on version 1 produce exactly one version 2 and seven `409 Conflict` responses. A `UNIQUE` constraint on the replaced version arbitrates, so no edit is silently lost.
3. *A retried transaction keeps its first decision.* Ten concurrent submissions of one transaction ID yield one `201 Created`, nine replays and one ledger row. After the admin tightens the policy, a replay still returns the original version 1 approval, and the same ID with a different amount is rejected with `409`.
4. *History is append-only.* `UPDATE`, `DELETE` and `TRUNCATE` on the ledger, policy versions, decisions and audit log are rejected by triggers.
5. Malformed input (zero amount, missing ID, lowercase currency code, unknown JSON field, uppercase category name) returns `400`.
6. *A correction reverses and reposts.* An expense posted at $56.42 because the tip was missed is corrected to $70.52: the ledger reads +$56.42, −$56.42 reversing the first entry, +$70.52. Replaying the same correction ID changes nothing, and reusing it with a different reason returns `409`. The live meals limit is then raised to $100. A second correction to $80.00 still only reverses the $70.52 entry, because $80.00 is over the $75 limit of the original policy version: the expense turns `reversed`, its ledger rows sum to $0.00, and the reason reads "$80.00 exceeds the meals limit of $75.00". Correcting a reversed expense returns `409`. The two audit rows name the operator and hold the fields before and after. A correction that changes nothing, lacks a reason or a positive amount, or has a malformed date or currency returns `400`; an unknown expense returns `404`.

**Authorization tests** (`local.py test`):

1. Every `/api` route answers `401` to an unknown token, and `403` or `404` to a signed-in person without the role it needs.
2. Someone holding every role still cannot approve or correct their own expense, including one filed under their address in another case with stray spaces.
3. A manager cannot decide after escalation, and finance cannot decide before it.
4. An employee's list holds only their own expenses; a manager's holds everyone's.
5. Expired, replaced and revoked tokens stop working, and an agent's token does not sign in to the UI.

**Migration test**: five processes that open one empty database at the same moment all succeed and leave one seed policy. Without the lock it fails.

**v1 contract tests** (`local.py test`: real HTTP server, PostgreSQL and Temporal, a fresh database per test, and two clients, one with both scopes and one with `check_policy` only):

1. `check_policy` returns exactly `{category, outcome, receiptRequired, reasons, policyVersion}`. A $40 Blue Fern Cafe meal gives meals, approved, receipt required, both reasons and version 1; an explicit category overrides the directory's.
2. `submit_expense` returns `202 {id, status: "submitted"}` and nothing else for a new expense, `200` for the same id and content, and `409 conflict` for the same id with a different receipt.
3. Ten rejected calls: missing, unknown and non-Bearer tokens get `401 unauthenticated`. The check-only client calling `submit_expense` gets `403 forbidden`, even with a malformed body. An unknown field, a non-JSON body, a zero amount, a lowercase currency and a missing receipt get `400 invalid_request`. Every error body is exactly `{error: {code, message}}`, and every response is `application/json`.
4. The log lines carry method, client, status and latency, and never the receipt text, the employee or a token. After the Temporal client is closed, a submission fails with `500` and its line adds only an error category.

**Workflow integration tests** (`local.py test`: real Temporal dev server, real PostgreSQL, the worker as a separate OS process, the API in process):

1. *Approval survives worker loss and escalates.* A $600 flight (travel limit $500) waits for approval with a 4-second approval timeout. Once the workflow history shows `TimerStarted`, the worker process is killed. With no worker running, the history then shows `TimerFired`, while the expense is still `needs_approval` because nothing has executed. Only then does a new worker process start; it runs the escalation, and the expense turns `escalated`. Finance approves through the API, and the expense posts one $600.00 travel entry whose ID matches the workflow result. The audit trail reads `system expense.escalated; finance@example.test expense.approved`. Afterwards, resubmitting the same expense returns `202` and adds nothing, resubmitting the same ID with different content returns `409`, and approving a posted expense returns `409`.
2. *A retried posting writes one ledger entry.* The worker runs with `CRASH_AFTER_LEDGER_INSERT=1`, so it exits (status 3) right after the posting transaction commits and before Temporal learns the activity finished. At that point one ledger row exists and the workflow is still running. After the 10-second activity timeout, a new worker retries the posting. The workflow history shows the posting activity on attempt 2, the workflow returns the original entry's ID, and the ledger still holds exactly one $18.40 meals row.
3. *An unreadable receipt ends without posting.* A receipt with no total, read by the rules parser, ends the workflow in `needs_receipt` with no ledger row. Posting it anyway returns an error classified as permanent, not one to retry.
4. *An agent submits over MCP and a person approves.* The official MCP Go SDK client starts `spend-guard-mcp` as a child process, with the real API, worker, PostgreSQL and Temporal behind it. `tools/list` returns exactly `check_policy` and `submit_expense`. `check_policy` on a $600 flight answers `needs_approval` in `travel`. `submit_expense` with that receipt, repeated until the workflow has evaluated it, reports `needs_approval` with "$600.00 exceeds the travel limit of $500.00". A manager approves through the HTTP API, the next `submit_expense` call reports `posted`, and the ledger holds one $600.00 entry. The check-only client's `submit_expense` gets the tool error `forbidden: client policy-bot may not call submit_expense` and creates nothing, and an unknown token gets `unauthenticated: …`. The MCP server's log holds the tool, status and latency, not the token or the receipt.

5. *An expense without a workflow is picked up.* Expenses are put in PostgreSQL in each unfinished state with no workflow behind them, as if a server had stopped halfway or Temporal had lost its data. The sweep starts one workflow for each, which continues from the stored state: an expense that a manager had already approved posts without asking again, and one still waiting can be approved. Expenses that are finished or too recent are left alone.

These tests kill worker processes only. A separate project, Payout Replay, examines worker loss on both sides of a commit.

**Budget tests** (`local.py test`):

1. *A budget holds across processes.* Two servers and the expense worker decide 90 spends of $10 at the same moment against a $200 budget. Exactly 20 are approved, whichever process gets there first, and the ledger holds $200.
2. *Months and currencies.* Entries at the first and last moment of the month count, and entries just outside it do not, although the database sessions that write and read them use the time zones of New York and Kiribati. Euros do not count.
3. *Reasons, replays and corrections.* The decision says how much was left. Repeating a transaction returns its first decision without using budget again. A correction past the budget goes through, and the next spend then finds nothing left.
4. *Opposite corrections do not deadlock.* Forty corrections at once move money from travel to meals and from meals to travel.
5. *An existing ledger counts.* The migration runs on a ledger from before budgets existed, and a budget set afterwards includes it.

Every integration test also ends by comparing the running totals with a sum over the ledger.

**Rate limit and TLS tests** (`local.py test`): a caller over the limit gets `429` with `Retry-After` while others are served; a person and an agent with the same name are counted apart; unknown tokens leave nothing in memory. A server given a new certificate file uses it for the next connection without a restart.

**Alert tests** (`promtool test rules deploy/alerts_test.yml`): every alert fires on a series that should trigger it, and none fires on a healthy one.

**Compose smoke test** (`scripts/smoke.sh`, the built image with real PostgreSQL, Temporal, Jaeger, Prometheus and Grafana containers): an employee's own approval is refused; a manager's approval that arrives while the worker is killed still posts exactly one ledger entry once a worker returns; one trace holds both the HTTP request and the worker's posting; Prometheus reaches both processes, and Grafana has the dashboard; both databases are deleted while an expense waits, and after a restore that expense is approved and posted; and both processes exit with status 0 on `SIGTERM`.

**Kubernetes smoke test** (`scripts/k8s-smoke.sh`): the manifests start two servers and two workers. One client sends requests back to back while every pod is replaced, and none fails. An expense that was waiting for its manager throughout is then approved and posted.

**Browser checks** (`local.py e2e`, headless Chromium against the real server, worker, database and Temporal):

1. A wrong token does not sign in.
2. A $40 meal is approved with "Receipt required" under policy v1. The admin then edits the limit, the blocked list and the receipt threshold on the policy page and saves version 2. On the transactions page the blocked merchant is declined, the new $30 limit sends a $40 meal to approval without a receipt flag, and the audit page shows one `policy.update` row by the acting admin and one card ledger entry.
3. An employee's $478.80 hotel receipt (lodging limit $300) shows "Waiting for manager" with the over-limit reason and nothing posted, and offers the employee no way to approve it. A manager signs in and approves it with a note, and the page shows "Posted", one $478.80 lodging ledger entry and the `expense.approved` audit line.
4. A receipt where the rules parser misses a tip on the customer copy posts $13.56. An operator signs in and corrects the amount to $16.27 with a reason, and the expense shows three ledger rows: +$13.56, −$13.56 marked "reverses #…", and +$16.27, plus the `expense.corrected` audit line and the corrected amount.

The browser specs run serially against one server and database, and each is written to pass in any order.

**Do the tests notice a bug?** The 23 mistakes below were put into the code one at a time, and each made a test fail. At first, letting a budget refuse a correction, and dating a ledger entry by the session's time zone, went unnoticed; those two tests were strengthened.

- *Budgets:* no lock; a repeatable-read snapshot taken before the lock; corrections without a lock; approved expenses not counted; another currency counted; the wrong month read; entries dated by the session's time zone; the existing ledger not totalled; totals replaced instead of added to; off by one cent; an overflowing sum; a negative remainder shown; corrections refused for lack of budget; the policy check ignoring budgets; a policy without budgets accepted.
- *Rate limits and tokens:* agents not limited; a person and an agent sharing a limit; no `Retry-After`; a revoked agent not audited.
- *Recovery and TLS:* an approved expense waiting for approval again; the sweep ignoring an expense's age; the sweep ignoring waiting expenses; the certificate read only once.

Nothing here tests a network partition, a power loss or a cluster that runs for a long time.
