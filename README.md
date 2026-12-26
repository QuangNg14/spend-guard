# Spend Guard

Spend Guard decides company card spends and expense reports against a policy, holds monthly budgets when requests arrive at the same moment, waits days for a person to approve, and posts each expense to an append-only ledger exactly once. Go, PostgreSQL, Temporal and React.

![Grafana dashboard: expenses waiting for a manager, decisions per minute, budget used by category, and latency](docs/dashboard.png)

It runs on synthetic data and has never served real users. [Limits](#limits) lists what a company would still have to add.

| What it promises | How that was checked |
| --- | --- |
| A budget is never overspent without a person agreeing | 90 spends of $10 sent at once to two servers and the expense worker, against a $200 budget: exactly 20 are approved. Without the lock, the same test overspends. |
| A budget check costs the same all month | With 400,000 ledger entries in the month a decision takes 8.2 ms, about the same as with none (median, 16 clients). Adding up the ledger instead took 87 ms. |
| An approved expense posts once | The worker is killed after the ledger commit and before Temporal hears of it. The retry finds the entry instead of adding one. |
| A backup is enough to recover | PostgreSQL and Temporal are both deleted while an expense waits for its manager. The restored ledger matches, and that expense is approved and posted. |
| Deploying drops nothing | On Kubernetes, every pod is replaced while one client sends requests back to back: 6,032 requests, none failed. |
| The language model decides nothing | It extracts receipt fields; code recomputes the decision. On 48 synthetic receipts it reached the right end state 48 times in each of three runs, against 30 for a rules parser. [One safeguard was added after an earlier run failed](docs/receipt-agent.md#results-on-the-test-split). |

[docs/testing.md](docs/testing.md) describes every test. 23 bugs were put into the code one at a time to see whether the tests notice; all 23 were caught, two of them only after a test was strengthened.

```mermaid
flowchart LR
  B[People, in a browser] -->|/api, by role| S[Server x2]
  A[Agents, over MCP or HTTP] -->|/v1, by scope| S
  S -->|policy, budgets, decisions, ledger| P[(PostgreSQL)]
  S -->|start, approve| T[Temporal]
  T <-->|steps, timers, retries| W[Worker x2]
  W -->|one ledger entry per expense| P
  W -->|receipt text| M[Language model or rules parser]
```

PostgreSQL holds everything that must survive. Temporal holds only the waiting and retrying, and can be rebuilt from PostgreSQL.

## Try it

**In the browser**, with nothing to install: [![Open in GitHub Codespaces](https://github.com/codespaces/badge.svg)](https://codespaces.new/QuangNg14/spend-guard?quickstart=1)

It starts the whole system with sample data in a few minutes, on your own free GitHub allowance. When the PORTS tab lists port 80, open it and enter as an employee, a manager or an admin with one click. Only you can reach it. Delete the codespace afterwards.

**With Docker only**, the whole system:

```sh
export POSTGRES_PASSWORD=choose-one
docker compose up -d --build
docker compose exec server /app/person -id you@example.test -roles admin,approver     # prints your sign-in token once
docker compose exec server /app/person -id dana@example.test                          # an employee without extra roles
```

The app is on http://127.0.0.1:8080, the dashboard on 3000, Temporal's UI on 8233, traces on 16686 and metrics on 9090.

Set a budget on the Policy page, submit card spends until it runs out, then sign in as Dana and submit a receipt that needs your approval:

![Policy page: a limit per spend and a monthly budget for each category, with a bar showing how much is used](docs/policy.png)

**For development**, `scripts/local.py` runs the processes directly against a throwaway PostgreSQL and Temporal, and removes both when it exits. It needs Go 1.26+, Node 22+, Python 3.9+, Docker, and PostgreSQL 16 installed locally (`initdb`, `pg_ctl`; set `PG_BIN` if they are not on the path).

```sh
(cd web && npm ci && npx playwright install chromium && npm run build)
python scripts/local.py up      # UI and API on http://127.0.0.1:8080, plus the expense worker
python scripts/local.py test    # unit and integration tests
python scripts/local.py e2e     # browser tests
python scripts/local.py bench   # decision latency, with and without budgets
go run ./cmd/eval               # scores the committed model recordings; needs no database
```

`up` prints the file that holds sign-in tokens for an admin, a manager, finance, an operator and an employee. Set `APPROVAL_TIMEOUT=1m` to watch an expense escalate instead of waiting 48 hours. `local.py` builds with `-trimpath`, because Microsoft Defender flagged the server's default build as a false positive.

## How a decision is made

`policy.Evaluate` applies every rule and keeps the most severe outcome, with one reason per rule that fired:

| Rule | Outcome |
| --- | --- |
| Merchant on the blocked list (case and surrounding spaces ignored) | declined |
| Category has no limit configured | declined |
| Merchant category unknown | needs approval |
| Currency other than USD (limits and budgets are in USD) | needs approval |
| Amount above the category's limit per spend | needs approval |
| Amount above what is left of the category's monthly budget | needs approval |
| Amount at or above the receipt threshold | adds "receipt required" |

`POST /api/transactions` reads the current policy, evaluates, stores the decision with its policy version, and for an approved spend inserts the ledger entry, all in one PostgreSQL transaction. The transaction ID is the idempotency key.

### Monthly budgets

A budget is optional and belongs to a category. What counts against it is everything the category booked in the ledger this calendar month (UTC), plus expenses that are approved and not booked yet.

**Two spends must not use the same money.** Each could read $15 left, find that $10 fits, and be approved. So a decision in a category with a budget first takes a PostgreSQL advisory lock for that category and holds it until it commits. The next decision then reads a total that includes the first. The lock works across servers and workers because PostgreSQL holds it, and other categories do not wait.

**The total must not get slower.** The first version added up the month's ledger entries while holding the lock, and a decision slowed from 8.5 ms to 87 ms once the month held 400,000 entries. Now a trigger adds every insert to a running total per account, month and currency, in the same transaction. The ledger is append-only, so nothing else can change the total, and every integration test ends by checking that totals and ledger agree.

**A person may go over.** An approval is a decision to spend, so it is not refused for lack of budget, and neither is a correction, since that money is already gone. The next automatic decision then finds nothing left.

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

**An expense never waits for nobody.** The receipt goes to PostgreSQL and the workflow to Temporal, so a server that stops in between would leave an expense that no workflow handles. Each server looks for these: once a minute among expenses the system should be working on, and at start and once an hour among those waiting for a person. Starting a workflow that already exists changes nothing. A new one continues from the status in PostgreSQL, although its approval timers start again.

The worker reads receipts with a rules parser, or with a local language model when `MODEL_URL` is set. [docs/receipt-agent.md](docs/receipt-agent.md) covers the agent, its evaluation and what went wrong first.

## Operator corrections

A posted expense with a mis-extracted field is corrected from the expense view. The operator edits the fields, gives a reason and submits `POST /api/expenses/{id}/corrections` with a correction ID. One transaction locks the expense, then:

1. records the request in `corrections`, keyed by expense and correction ID. A retry with the same fields and reason changes nothing; the same ID with different content returns `409`;
2. reverses the active ledger entry with a negative entry that points at it (`reverses` is `UNIQUE`, so an entry can be reversed only once);
3. re-evaluates the corrected fields under the policy version of the original decision, not the live one;
4. posts a corrected entry if that evaluation approves, and otherwise leaves the expense `reversed`;
5. updates the expense and writes an `expense.corrected` audit row with the actor, the reason, the fields before and after, and the entry IDs.

The ledger idempotency keys quote both IDs (`correction:"<expense>":"<correction>"`), so no pair of IDs can collide. No ledger row is ever updated, so an expense's ledger rows always sum to what it currently costs.

## Who may do what

People sign in with a bearer token from `cmd/person`. Each has an expiry (seven days unless `-ttl` says otherwise), issuing a new one replaces the old, `-revoke` ends access at once, and only its SHA-256 is stored. The server checks the token and the role on every request; the UI only hides what would be refused.

| Role | May |
| --- | --- |
| anyone signed in | submit their own expenses and see only those; read the policy |
| `approver` | see all expenses; decide one that waits for a manager |
| `finance` | see all expenses, the ledger and the audit log; decide one after it escalates |
| `operator` | see all expenses; correct a posted one |
| `admin` | see everything; edit the policy; submit card transactions |

Nobody decides on or corrects their own expense, whatever roles they hold. The comparison ignores case and outer spaces, because an agent types the employee's name into `/v1`. `signedIn` in `api/auth.go` is the only place that turns a request into a person, so swapping these tokens for an identity provider changes one function.

The UI keeps the token in `sessionStorage` and sends it in a header, so another site cannot make the browser use it. Script running on the page could read it, so a content security policy allows scripts from this server only.

Issuing and revoking a token leaves an audit row, for people and for agents. Pass `-by` with your name so that it says who did it.

## Agent-facing API (v1) and MCP server

Agents get a small versioned contract under `/v1`, separate from the UI's `/api`. Every call needs `Authorization: Bearer <token>`. Each client has its own token and a list of the methods it may call. `/v1` has no approval method: approvals come from people who signed in to the UI.

| Method (scope) | Request | Success |
| --- | --- | --- |
| `check_policy`: `POST /v1/policy-checks` | `{merchant, category?, amountCents, currency}`; the category defaults to the merchant directory's | `200 {category, outcome, receiptRequired, reasons, policyVersion}` |
| `submit_expense`: `POST /v1/expenses` | `{id, employee, receiptText}` | `202 {id, status, outcome?, reasons?}` when new; `200` with the current state when the same id and content was already submitted |

Errors have the shape `{"error": {"code", "message"}}`:

- `401 unauthenticated`: the token is missing, malformed, unknown or expired.
- `403 forbidden`: the client lacks the method's scope (checked before the body is read).
- `400 invalid_request`: the body is malformed or a field is invalid.
- `409 conflict`: the same id was already used with different content.
- `429 rate_limited`: the client sent too many requests; `Retry-After` gives the seconds to wait.
- `500 internal`: an unexpected server error.

**Tokens.** `go run ./cmd/apiclient -id expense-bot -scopes check_policy,submit_expense` (with `DATABASE_URL` set) prints a new token once. It works for 90 days unless `-ttl` says otherwise, and `-revoke` ends it at once. Only its SHA-256 is stored, in `api_clients`. `local.py up` mints one for client `local-agent` and writes it to a file in its temp folder.

**MCP.** `cmd/spend-guard-mcp` is a stdio MCP server built on the official MCP Go SDK (v1.8.0). It exposes `check_policy` and `submit_expense`, with input schemas taken from the v1 request types, and forwards each call with its client's token. A v1 error becomes a tool error such as `forbidden: client policy-bot may not call submit_expense`. The server holds no authority of its own; the API enforces scopes. An MCP host runs it with:

```json
{ "mcpServers": { "spend-guard": {
    "command": "C:\\path\\to\\spend-guard-mcp.exe",
    "env": { "SPEND_GUARD_URL": "http://127.0.0.1:8080", "SPEND_GUARD_TOKEN": "<token from apiclient>" } } } }
```

**Logs.** The API logs one line per call with its method, client, status and latency, and the MCP server logs `tool=submit_expense status=202 latency=…`. A failed call adds a category such as `database 22021` or `temporal Unavailable`, never the error text. Neither logs request bodies, receipts or tokens.

## Operations

| Concern | What it does |
| --- | --- |
| Dashboard | `deploy/grafana` provisions the one above: waiting, escalated and stuck expenses, decisions by outcome, budget used, errors, latency, and failed steps. |
| Metrics | `/metrics` on `OPS_ADDR`, away from the public port: requests, decisions, open expenses, budgets, and the Temporal SDK's own. |
| Traces | OpenTelemetry. One trace runs from the HTTP request through the workflow to the worker's ledger posting. |
| Logs | JSON on standard error, with the trace ID when there is one. Never a receipt, a request body or a token. |
| Health | `/healthz` answers while the process runs. `/readyz` also needs PostgreSQL and Temporal, and turns negative as soon as shutdown starts. |
| Rate limit | Each person and each agent has a limit of its own, counted in each server. Beyond it: `429` with `Retry-After`. |
| TLS | Set a certificate and key and the server speaks HTTPS, reading the files again for each connection so that a renewed certificate needs no restart. Or terminate TLS in front of it. |
| Migrations | Numbered SQL in `store/migrations`, applied at start under a PostgreSQL lock, so processes that start together take turns. |
| Shutdown | On `SIGTERM` the server finishes open requests and the worker finishes running steps, for up to 10 seconds. A step cut off after that is retried by another worker, and each one is idempotent. |
| Image | One distroless image that runs as a non-root user with a read-only filesystem. |

### Settings

| Variable | Default | |
| --- | --- | --- |
| `DATABASE_URL` | required | PostgreSQL. Add `pool_max_conns` to change the connection limit, which is otherwise 4 or the number of CPUs. |
| `TEMPORAL_ADDRESS` | `localhost:7233` | `TEMPORAL_NAMESPACE`, `TEMPORAL_API_KEY` and `TEMPORAL_TLS_*` also work, as in Temporal's own tools. |
| `LISTEN_ADDR` | `127.0.0.1:8080` | The app. |
| `OPS_ADDR` | off | Metrics and health checks. |
| `TLS_CERT_FILE`, `TLS_KEY_FILE` | off | Serve HTTPS. |
| `RATE_LIMIT` | `20` | Requests per second for each caller, with bursts of twice that; `0` turns it off. |
| `APPROVAL_TIMEOUT`, `ESCALATION_TIMEOUT` | `48h`, `24h` | How long a manager, then finance, has to decide. |
| `MODEL_URL`, `MODEL_API_KEY` | off | An OpenAI-compatible server for the receipt agent. |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | off | Where to send traces. |

### When an alert fires

| Alert | Do this |
| --- | --- |
| `ServerErrors` | The `error` field in the server's log names the dependency that fails: `database` or `temporal`. Open the trace of one failed request. |
| `TargetDown` | Look at the process: if it runs but `/readyz` fails, its log says which dependency is missing. |
| `NoWorker` | Start workers. Temporal has kept every step, and they continue where they stopped. |
| `ActivitiesWait` | Add workers. They share the queue, so nothing else changes. |
| `ActivityFailures` | Read the worker's log for that step. `Extract` usually means the model server is down; after three attempts the expense goes back to the employee. |
| `ExpensesStuck` | An expense has had work to do for an hour. Open its workflow in Temporal by the expense ID. If it has none, a server starts one within the hour, or at once when you restart a server. |

### On the internet, from one machine

```sh
export POSTGRES_PASSWORD=... DOMAIN=spend.example.com   # DOMAIN must already point at this machine
docker compose -f compose.yaml -f compose.public.yaml up -d --build
```

[`compose.public.yaml`](compose.public.yaml) adds a Caddy proxy that gets and renews the certificate, redirects HTTP to HTTPS and opens only ports 80 and 443. The dashboard, traces, metrics and Temporal's UI have no sign-in and stay on loopback; reach them with `ssh -L 3000:127.0.0.1:3000 you@machine`. It was tested with a certificate from Caddy's own authority on `localhost`, not yet with a public domain. At rest the whole stack used about 450 MB of memory; building the image takes more. After Docker was restarted, as in a reboot, it answered again within seconds with its data. One machine has no failover, so schedule `scripts/backup.sh` and copy the file elsewhere.

### A public demo

[`scripts/demo-server.sh`](scripts/demo-server.sh) turns a new Ubuntu 24.04 machine (2 CPUs, 4 GB) into a demo that anyone may enter. Paste this where the cloud provider asks for a startup script, and point the domain at the machine:

```sh
#!/bin/bash
export DOMAIN=spend.example.com   # leave this line out to use a free sslip.io name
curl -fsSL https://raw.githubusercontent.com/QuangNg14/spend-guard/main/scripts/demo-server.sh | bash
```

The sign-in page then offers a manager, an employee and an admin, each one click away. They are ordinary sign-ins: the proxy serves their tokens in a file that exists only in the demo ([`compose.demo.yaml`](compose.demo.yaml)), so the server has no demo mode to misuse. Visitors share one set of made-up data and can type anything into it, so [`scripts/demo.sh`](scripts/demo.sh) deletes it all and starts over every two hours. Requests that arrive meanwhile wait for the new server: during a reset under steady requests none failed, and the slowest took 5 seconds. Never put real data in it.

### Kubernetes

[`deploy/k8s/spend-guard.yaml`](deploy/k8s/spend-guard.yaml) runs two servers and two workers with probes, disruption budgets, a network policy and no privileges. It expects PostgreSQL and Temporal elsewhere and reads their addresses from a Secret; its first lines say how to create it. `scripts/k8s-smoke.sh` deploys it to the current context in a namespace of its own, with throwaway databases, and checks the rolling restart described above.

### Backup and restore

```sh
scripts/backup.sh spend-guard.dump     # while the system runs
docker compose down -v                 # deletes both databases
scripts/restore.sh spend-guard.dump    # into the empty stack; refuses to overwrite data
```

A backup holds receipts and token hashes, so only its owner can read it. Restore into an empty Temporal, because a newer one would still hold finished workflows for expenses that the backup says are unfinished. Whatever happened after the backup is lost, so run it as often as you can afford to lose. A managed PostgreSQL with point-in-time recovery is the better choice in production.

### CI

Every push runs formatting, vet, staticcheck, `govulncheck`, `npm audit`, the receipt evaluation gate, every integration test under the race detector, the browser tests, the alert rules' own tests, the Compose smoke test with its restore, and the Kubernetes smoke test. When the containers change, it also starts the codespace and signs in.

## Decision latency

`POST /api/transactions` with unique IDs over keep-alive connections, 2,000 requests per run after 200 to warm up, three runs per row. Client, server and PostgreSQL 16 shared a 4-core Linux VM, with synchronous commits. `scripts/local.py bench` repeats the first two settings.

| Version and setting | Clients | p50 | p95 | p99 | Requests/s |
| --- | ---: | ---: | ---: | ---: | ---: |
| No budgets | 1 | 1.7 to 1.8 ms | 2.6 to 2.8 ms | 3.2 to 3.5 ms | 539 to 562 |
| No budgets | 16 | 5.8 to 6.5 ms | 8.4 to 9.1 ms | 9.9 to 11.9 ms | 2,380 to 2,591 |
| A budget on every category | 1 | 2.0 to 2.1 ms | 3.0 to 3.2 ms | 4.0 ms | 455 to 478 |
| A budget on every category | 16 | 7.1 to 8.5 ms | 10.6 to 12.2 ms | 13.3 to 14.8 ms | 1,835 to 2,146 |
| The same, 400,000 entries this month | 16 | 8.0 to 8.2 ms | 10.9 to 11.5 ms | 12.1 to 13.7 ms | 1,876 to 1,944 |
| The same, adding up the ledger instead | 16 | 86.4 to 90.0 ms | 142.1 to 146.2 ms | 167.6 to 175.6 ms | 167 to 174 |

The requests spread over four categories with a budget and one that the policy refuses, so four budget checks can run at once. A budget costs about a fifth of the throughput here, and more if all spending is in one category.

[docs/latency.md](docs/latency.md) has the earlier measurements: what synchronous commits, sign-in and telemetry cost.

## Limits

- Synthetic merchants, receipts and amounts; no card network, no real users and no public deployment.
- People sign in with tokens an administrator hands out. A company would use its identity provider (OIDC) instead. An agent with `submit_expense` can file for any employee name it types.
- Budgets are per category for the whole company, not per team or person, and count US dollars only.
- Decisions in one category with a budget run one at a time, which caps that category at one decision per commit.
- The rate limit is per server, so two servers allow twice as much. It limits known callers; a flood of unknown tokens costs one database lookup each until something in front stops it, which the Caddy proxy above does not.
- The server checks the role for an expense's stage and then signals the workflow, so a manager's decision already on its way when the expense escalates still counts.
- A policy edit needs one admin, and the database user the server runs as also owns the tables, so the append-only triggers stop mistakes rather than an attacker who controls that account.
- Compose runs one Temporal dev server and one PostgreSQL without replicas. No test covers a network partition or losing power.
- The MCP server speaks stdio only, and there is one API version.
- `needs_receipt` ends the workflow; a person resubmits a readable receipt under a new ID. Corrections apply only to posted expenses.
- The receipts are text from one generator, not photographs, and one model and one prompt were evaluated. [What that evaluation does not show](docs/receipt-agent.md#limits).
