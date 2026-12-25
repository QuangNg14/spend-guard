# Earlier latency measurements

The [README](../README.md#decision-latency) has the current numbers. These explain two choices: commits wait for the disk, and every request looks its token up.

`python scripts\local.py bench` starts a fresh database and the server on loopback. `cmd/loadtest` then sends 200 warm-up and 2,000 measured `POST /api/transactions` requests with unique IDs over keep-alive connections. The mix of five merchants and amounts yields 1,014 approvals (each of which also inserts a ledger row), 579 that need approval and 407 declines.

| Commit setting | Concurrent clients | p50 | p95 | p99 | Throughput |
| --- | ---: | ---: | ---: | ---: | ---: |
| `synchronous_commit = on` (used) | 1 | 4.6 ms | 12.1 ms | 15.4 ms | 178 req/s |
| `synchronous_commit = on` (used) | 16 | 11.6 ms | 38.9 ms | 136.5 ms | 960 req/s |
| `synchronous_commit = off` (comparison only) | 16 | 8.9 ms | 29.9 ms | 92.9 ms | 1,162 req/s |

The trade-off: each decision reads the current policy and writes the decision and its ledger entry in one transaction, which waits for the WAL flush before answering. In one run per setting, asynchronous commit showed a 2.7 ms lower p50 and a 9 ms lower p95 at 16 clients, but a crash could then lose an approval the caller had already been told about, so it stays on. The policy is read on every request rather than cached (`ORDER BY version DESC LIMIT 1` on the primary key, inside the same transaction), so a submission made after a policy save has committed is decided under the new version.

Conditions: one run per setting on the development laptop (Windows, native PostgreSQL 16 with fsync on, client and server on the same machine, other workloads running). The numbers describe that machine only, and they predate sign-in and telemetry.

**What sign-in and telemetry cost.** The version before and the version after were run in turn on a 4-core Linux VM, three times each, with `synchronous_commit = on`. (One of the three earlier runs did not start: the server and the worker raced to create the schema, which the migration lock now prevents.)

| Version | Concurrent clients | p50 | p95 | p99 | Throughput |
| --- | ---: | ---: | ---: | ---: | ---: |
| before | 1 | 1.3 ms | 2.0 to 2.1 ms | 2.6 ms | 703 to 715 req/s |
| after | 1 | 1.3 to 1.4 ms | 2.1 to 2.2 ms | 2.8 to 2.9 ms | 655 to 716 req/s |
| before | 16 | 4.3 ms | 6.4 to 6.5 ms | 7.7 to 7.9 ms | 3,523 to 3,544 req/s |
| after | 16 | 5.0 to 5.3 ms | 6.9 to 7.7 ms | 8.0 to 9.7 ms | 2,866 to 3,078 req/s |

Each request now also looks its token up in PostgreSQL. Caching tokens would win most of that back, but a revoked token would then keep working until its cache entry expired.
