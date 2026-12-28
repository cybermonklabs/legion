# #12926 at 550e12db: run or carry

The head merges main at f18c28cb (#13272's squash) into 99443bc7. Its tree a211b188 equals the clean merge of 746e7a20 (the squash's parent) with 99443bc7. So what is new is main's fd17fb18..746e7a20, 49 commits.
My passes: 99443bc7, which carries its runs from 2fd67368 (merge of main fd17fb18). The planted faults ran at 0fcddb6c and c3bfefb3, (27) again at 2fd67368.

| What | Decision | Reason |
|---|---|---|
| c-burst: the pod test with its time | run | every read and record of the outbox goes through store.Pool, which #7004 (746e7a20) rewrote |
| c-burst: its control (window 1) | carry | the control edits the window alone; the new pool cannot make a window of 1 meet the limits, 4.19 s against 1 s |
| c-order: 78 named cases of the outbox, 90 of duty, 21 of cmd/dispatch | run | the same pool |
| c-order: the roll of two real builds | run | the same pool, and the older build is now f18c28cb |
| c-order: outbox_natslive_test on nats-server 2.10.29 | run | the same pool |
| c-order: named cases of internal/bus, natsgrant and infra | carry | main changed no file of internal/bus or natsgrant, and in infra only a gcp ping test, its sleep list and routes_test.go. Their tests link testnats/snapshot.go (nobody there calls it) and, in bus and infra/core, pgmigrate through the broker's store |
| c-order: the 31 planted faults | carry | the architect asked for none; each edits outbox, bus, duty, natsgrant or cmd/dispatch code of ours that main did not change |
| c-stream, all, with its controls | carry | main changed no file of internal/bus, no product file of cmd/listener, and no nats-server or nats.go version; main's generation is 9 and ours 10 |
| c-import, with its controls | carry | at 550e12db git grep finds orbit.go's import path in Go files of internal/bus and in the rule's own test alone; main changed no file of internal/textcheck |

Not repeated and not claimed at this head: my drives of the real programs in the pod, main's other 345 outbox tests and its two-process cases. They stand at the commits that the record names. v50 names none of them.
