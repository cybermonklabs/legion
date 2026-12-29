# Run or carry at ff0fdc2e (cybermonklabs/legion#15475)

c7016f11 merged with main 64c37572. Diff c7016f11..ff0fdc2e of the product and helper code of the packages that c-stream and c-import name: try/G.diff (internal/bus, internal/testnats, cmd/listener, natsgrant, internal/orbitimports, tests left out). In internal/bus: a new private topic prefix notifications.envoy.list. (stream.go: a constant and one entry of privateStreamSubjects), a quieter log line for the presence bucket (bucket_grant.go, connect.go), a takeover record left out (takeover.go), a comment (stored.go). The stream's writer, its keeper, its settings and streamConfigGeneration (10; main's is 9) are the same.

| Check | Part | Run or carry | Reason |
|---|---|---|---|
| c-stream | the ten named cases of internal/bus; the two cases of legacycap on nats-server 2.10.29 | run: they are in the Bazel tests of internal/bus and internal/bus/legacycap at this head (part 01) | the package's files changed |
| c-stream | the same ten with -race | carry from 63f960f3 (result 987895c0) | the code that they drive is the same |
| c-stream | controls s1, s2, s3, in process and on 2.10.29 | carry from 63f960f3 | the functions that they edit (updateStream's keeps, updateStreamServed, the version check) and the cases that must fail are the same |
| c-stream | the drive: real listeners, takeover, rollback, takeover, operator-made start, rollback | carry from 63f960f3 | the stream's writer and keeper are the same; main also changes the listener's start (it refuses a broker URL that names localhost under a proxy, which the drive's 127.0.0.1 is not), role takeover, sweeps and dead letters, and the drive uses none of these |
| c-import | the import rule on the whole tree | run (part 01) | it reads every Go file |
| c-import | three planted imports | carry from 63f960f3 (result 9d36aa6e) | the rule's file is the same |
