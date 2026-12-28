# Run or carry at 78f76d80, the pushed head of #12926, Verification v45, spec v38

Head `78f76d8079f4fc774beb13b7bb3f4c8eb9da19fe`, tree `f08c266c7c9acbe3a056fc4aa1902f3b94160380`. Two commits after `0f3a777d`:
- `27c53a77` merges main `d0b51664`. Its only conflict was `scripts/e2e/dispatch-claimant-delivery.sh`, which main deleted.
- `78f76d80` changes six Go tests, one BUILD file and one browser test (`diffs/last-78f7.diff`). No product code.

No product file that this pull request changes was changed by hand in the merge. Of main's product changes, one is in `internal/dispatch/outbox` (a condition in `intents_copy.go`), one in `internal/bus` (a comment in `stream.go`), one in `cmd/dispatch` (`startup_store_loops.go` starts one more background fill), none in `internal/dispatch/duty` or `natsgrant`. The outbox also uses two that changed elsewhere: `store/pool.go` and `model/model.go` (comments alone in both). `internal/testnats` and `internal/testwait` changed how a test's NATS server stops.

| Check | Decision | Why |
|---|---|---|
| c-stream | run whole, with S1 to S3 and the 2.10 row and its S3 | testnats runs every one of its cases, and the generation of main is read again |
| c-import | run, with its three controls | It reads the imports of every Go file, and main brings many |
| c-order: every named case, all eight groups | run | testnats and testwait changed under all of them |
| c-order: the six changed tests | run ten times each with -race | They changed |
| c-order: controls 10, 25, 28 and mine x02, x06, y4, y5 | run | Each makes a changed test fail. y5 is new: a session's grant reaches Dispatch's reply prefix |
| c-order: the two-build roll, control 27 | run | The base's build is now main d0b51664 |
| c-order: the old server (2.10.29) | run | testnats starts it |
| c-order: my two whole-Dispatch cases; the real programs (kill, pause, restarts, start without NATS, start without ENVOY_MACHINE_ID) | run | Dispatch's start changed |
| c-order: controls 1 to 9, 11 to 24, 26, 29 to 31 and mine x01, x03 to x05, x07 to x15, y1 to y3 | carry from 7d289647 (y1 to y3 and the reruns of 8 and 11 from 0f3a777d) | No function that a control edits changed since, and no named case of a carried control did: compared function by function between 7d289647 and 78f76d80. 18 and 26 edit a test file that changed elsewhere |
| c-order: controls 30 and 31 in a whole Dispatch | carry from 7d289647 | The same |
| c-burst: pod test | run, as one case of the outbox group | testnats runs it |
| c-burst: window of 1 | carry from 7d289647 | The case and the send path did not change |
| c-burst: feedback pair | open | INFRA-7159 runs it on 33be4197 |

An independent reader (Carry78f7) challenged the carries: they stand. It named the two files above, which this list had left out.
