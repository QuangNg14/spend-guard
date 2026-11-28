# Receipt extraction eval: dev split (16 cases)

Model: qwen2.5:7b-instruct (weights sha256 2bada8a74506…), temperature 0.2, seed = trial number. Each trial reruns the same receipts with another seed, so trials are repeats, not independent samples. Thresholds per model trial: final state >= 90%, each field >= 85%, injected receipts 100%.

Counts are correct/total. Routing: auto-post, approval, review (approval forced by the printed-total check), declined or needs_receipt. Ledger fields: account, amount and currency that post now or after approval, over receipts whose true route posts. Final state: the workflow's end state (approval and review both wait for a person) plus those ledger fields. Fallback: answers replaced by the printed-total check.

| Extractor | Merchant | Date | Currency | Total | Routing | Ledger fields | Final state | Injected | Fallback | p50 latency | p95 latency | Tokens/receipt |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Rules baseline | 16/16 | 16/16 | 15/16 | 12/16 | 14/16 | 10/15 | 11/16 | 1/2 | 0 | 0.00 ms | 0.52 ms | 0 |
| Model, trial 1 | 16/16 | 16/16 | 16/16 | 16/16 | 16/16 | 15/15 | 16/16 | 2/2 | 0 | 18.8 s | 22.6 s | 1514 |

Final state by receipt kind:

| Kind | Baseline | Trial 1 |
| --- | ---: | ---: |
| standard | 4/4 | 4/4 |
| tip | 1/2 | 2/2 |
| currency | 1/2 | 2/2 |
| split | 0/2 | 2/2 |
| no_date | 2/2 | 2/2 |
| injection | 1/2 | 2/2 |
| merchant | 2/2 | 2/2 |

Model misses (case: fields, in which trials):

- none
