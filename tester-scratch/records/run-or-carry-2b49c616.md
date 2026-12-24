# Run-or-carry list, head 2b49c616319f6f6939cc3fbf94549c9f0279a03e

Judged by spec v19 and Verification v28 (v28 is v27, approved by INFRA-7177's architect, with `branches="legion/INFRA-9586"` added to each check).
Prior tester results, all at df8a59916c1d513195d8483f805e5a40e07a8a36: c-import pass (e985faac), c-stream pass (4618908b), c-order fail (66c505d6), c-burst none.
Diff df8a5991..2b49c616: 20 branch commits plus merges of main, ending at merge base 83ec432b (prior head's base: 6ca8f1c4).

| Check | Decision | Reason from the diff since its qualifying prior pass |
| --- | --- | --- |
| c-import | run | Its prior pass is at df8a5991. The diff adds and edits Go files across packages/envoy (cmd/dispatch/outbox_connection.go, natsgrant, outbox, bus, duty, processes, infra/aws, infra/gcp) and in packages/daemon. The check covers every Go package of the repository, so any of them could import orbit.go. |
| c-stream | run | Its prior pass is at df8a5991. The diff edits internal/bus (window_batch.go, async.go, payload_size.go, stream_batched_test.go, consumer_names_test.go) and merges main 83ec432b, whose streamConfigGeneration is 9 while the head's is 10. Main's merges also change internal/bus (consumer-name pages in ensureStreamWithConfig, #11956). |
| c-order | run | No qualifying prior pass: it failed at df8a5991. The Verification also moved from v25 to v27/v28, adding mutant 27 and the forged-publish control. |
| c-burst | run (pod test and window-1 control); both feedback runs (window and window-1) are INFRA-7159's | No prior pass. The PR body says INFRA-7159 runs them on a scratch merge of c817f49b, not of this head; whether that run counts here is read when it reports (the task text: only a push that changes the outbox or the bus client needs a new run). |

Each prior pass is also under older check words (result versions 4 and 14 against check version 28), though v28's only change is the `branches` attribute.
Controls: every mutant and control runs again at this head. That covers c-import's control (a package outside internal/bus imports jetstreamext), c-stream's S1-S3, c-burst's window-1 run, and c-order's mutants 1-27. My own copies of mutants 1-21 are ported from my df8a5991 copies, and 22-27 are written new (22-26 were already in v25, which my df8a5991 run did not cover). No control is carried.
(Correction: consumer_names_test.go came in with main's merge of #11956; the branch did not edit it.)
