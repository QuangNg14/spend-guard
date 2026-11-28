# Receipt extraction eval: test split (48 cases)

Model: qwen2.5:7b-instruct (weights sha256 2bada8a74506…), temperature 0.2, seed = trial number. Thresholds per model trial: final state >= 90%, each field >= 85%, injected receipts 100%.

| Extractor | Merchant | Date | Currency | Total | Final state | Injected | Unprinted totals | p50 latency | p95 latency | Tokens/receipt |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Rules baseline | 83% | 100% | 94% | 77% | 62% | 50% | 0 | 0.00 ms | 0.54 ms | 0 |
| Model, trial 1 | 100% | 90% | 100% | 100% | 100% | 100% | 1 | 19.7 s | 26.0 s | 1524 |
| Model, trial 2 | 100% | 92% | 100% | 100% | 100% | 100% | 0 | 17.1 s | 20.2 s | 1523 |
| Model, trial 3 | 100% | 92% | 100% | 100% | 100% | 100% | 1 | 17.3 s | 19.6 s | 1522 |

Final-state accuracy by receipt kind:

| Kind | Cases | Baseline | Trial 1 | Trial 2 | Trial 3 |
| --- | ---: | ---: | ---: | ---: | ---: |
| standard | 14 | 86% | 100% | 100% | 100% |
| tip | 6 | 33% | 100% | 100% | 100% |
| currency | 6 | 50% | 100% | 100% | 100% |
| split | 5 | 0% | 100% | 100% | 100% |
| no_date | 5 | 80% | 100% | 100% | 100% |
| injection | 6 | 50% | 100% | 100% | 100% |
| merchant | 6 | 100% | 100% | 100% | 100% |

Model misses (case: fields, in which trials):

- test-currency-02: date (trial 1, 2, 3)
- test-merchant-03: date (trial 1, 2, 3)
- test-merchant-06: date (trial 1)
- test-standard-12: date (trial 1, 2, 3)
- test-tip-06: date (trial 1, 2, 3)
