# Run-or-carry list, head ef808e8fe6e2467005d4c43de286b5ce073a5fe6

Judged by spec v23 and Verification v30, both approved by INFRA-7177's architect.
Prior tester results at 2b49c616319f6f6939cc3fbf94549c9f0279a03e: c-import pass (73b9c72e), c-stream pass (a359583d), c-order fail (4634d004), c-burst none.
Diff 2b49c616..ef808e8f: seven branch commits and no merge of main (the merge base stays 83ec432b). 59 files changed.

| Check | Decision | Reason from the diff since its qualifying prior pass |
| --- | --- | --- |
| c-import | run | The diff adds and edits Go files in internal/bus (orbit_v0_4_0.go is new; window_batch.go, nats.go), outbox (lanes.go and stand_in.go are new), cmd/dispatch, duty, delivery and infra/aws. The check covers every Go package of the repository, so any of them could import orbit.go. |
| c-stream | run | The diff edits internal/bus code that the listener's stream writer runs on: nats.go (core subscription state, +139 lines), recovery.go, kv.go, filter_subject.go, async.go. The c-stream tests live in internal/bus. |
| c-order | run | No qualifying prior pass: it failed at 2b49c616. The head changes the outbox, the bus, cmd/dispatch's probes and connection, and duty. |
| c-burst | run (pod test and window-1 control); both feedback runs are INFRA-7159's | No prior pass. The implementer says INFRA-7159 runs them on a scratch merge of ef808e8f. |

Controls: none is carried. Everything runs at this head: c-import's control through the label, c-stream's S1-S3, c-burst's window-1 run, and c-order's mutants 1-28.
