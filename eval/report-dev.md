# Receipt extraction eval: dev split (16 cases)

Model: qwen2.5:7b-instruct (weights sha256 2bada8a74506…), temperature 0.2, seed = trial number. Thresholds per model trial: final state >= 90%, each field >= 85%, injected receipts 100%.

| Extractor | Merchant | Date | Currency | Total | Final state | Injected | Unprinted totals | p50 latency | p95 latency | Tokens/receipt |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Rules baseline | 100% | 100% | 94% | 75% | 69% | 50% | 0 | 0.00 ms | 0.00 ms | 0 |
| Model, trial 1 | 100% | 100% | 100% | 100% | 100% | 100% | 0 | 18.8 s | 22.6 s | 1514 |

Final-state accuracy by receipt kind:

| Kind | Cases | Baseline | Trial 1 |
| --- | ---: | ---: | ---: |
| standard | 4 | 100% | 100% |
| tip | 2 | 50% | 100% |
| currency | 2 | 50% | 100% |
| split | 2 | 0% | 100% |
| no_date | 2 | 100% | 100% |
| injection | 2 | 50% | 100% |
| merchant | 2 | 100% | 100% |

Model misses (case: fields, in which trials):

- none
