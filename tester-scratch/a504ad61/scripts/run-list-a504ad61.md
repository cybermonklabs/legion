# Run or carry at a504ad61 (cybermonklabs/legion#15475)

Diff 80176d9f..a504ad61: 9132ec5c, which bounds a KV key by the request that carries it (bus/kv.go, bus/kv_leader_read.go, one test each in internal/bus and internal/store), and a merge of main 62f7df40, which changes no file of internal/bus, internal/store, internal/session, internal/textcheck, internal/testnats, cmd/listener, natsgrant, natsversion, go.mod or go.sum, and does change BUILD and bazel files.

| check | part | run or carry | why |
|---|---|---|---|
| c-stream | the 10 named tests of internal/bus | run | no pass of this pull request is recorded yet |
| c-stream | the 2 rows on nats-server 2.10.29, through their label | run | the same, and build files changed |
| c-stream | the three controls | carry from 80176d9f | bus/stream.go, its tests and legacycap are the same files; the repair touches key limits alone |
| c-stream | real listeners 9, 10, 9, 10 beside main's Dispatch | carry from 80176d9f | the stream's writer is the same; no key of the drive is near a limit |
| c-import | the rule on the unedited checkout, and its three planted imports | run | the rule reads its tree from build files that changed |
| the repair | the tester's edge sweep and direct get, the implementer's two tests, the store's, bus's and session's key and reap tests, three faults | run | new code |
