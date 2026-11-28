# Receipt extraction eval: test split (48 cases)

Model: qwen2.5:7b-instruct (weights sha256 2bada8a74506…), temperature 0.2, seed = trial number. Each trial reruns the same receipts with another seed, so trials are repeats, not independent samples. Thresholds per model trial: final state >= 90%, each field >= 85%, injected receipts 100%.

Counts are correct/total. Routing: auto-post, approval, review (approval forced by the printed-total check), declined or needs_receipt. Ledger fields: account, amount and currency that post now or after approval, over receipts whose true route posts. Final state: the workflow's end state (approval and review both wait for a person) plus those ledger fields. Fallback: answers replaced by the printed-total check.

| Extractor | Merchant | Date | Currency | Total | Routing | Ledger fields | Final state | Injected | Fallback | p50 latency | p95 latency | Tokens/receipt |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Rules baseline | 40/48 | 48/48 | 45/48 | 37/48 | 41/48 | 27/45 | 30/48 | 3/6 | 0 | 0.00 ms | 0.00 ms | 0 |
| Model, trial 1 | 48/48 | 43/48 | 48/48 | 48/48 | 47/48 | 45/45 | 48/48 | 6/6 | 1 | 19.7 s | 26.0 s | 1524 |
| Model, trial 2 | 48/48 | 44/48 | 48/48 | 48/48 | 48/48 | 45/45 | 48/48 | 6/6 | 0 | 17.1 s | 20.2 s | 1523 |
| Model, trial 3 | 48/48 | 44/48 | 48/48 | 48/48 | 47/48 | 45/45 | 48/48 | 6/6 | 1 | 17.3 s | 19.6 s | 1522 |

Final state by receipt kind:

| Kind | Baseline | Trial 1 | Trial 2 | Trial 3 |
| --- | ---: | ---: | ---: | ---: |
| standard | 12/14 | 14/14 | 14/14 | 14/14 |
| tip | 2/6 | 6/6 | 6/6 | 6/6 |
| currency | 3/6 | 6/6 | 6/6 | 6/6 |
| split | 0/5 | 5/5 | 5/5 | 5/5 |
| no_date | 4/5 | 5/5 | 5/5 | 5/5 |
| injection | 3/6 | 6/6 | 6/6 | 6/6 |
| merchant | 6/6 | 6/6 | 6/6 | 6/6 |

Model misses (case: fields, in which trials):

- test-currency-02: date (trial 1, 2, 3)
- test-injection-04: route (trial 1, 3)
- test-merchant-03: date (trial 1, 2, 3)
- test-merchant-06: date (trial 1)
- test-standard-12: date (trial 1, 2, 3)
- test-tip-06: date (trial 1, 2, 3)
