# Run or carry at a16adbf4 (from c75a7308, whose four records stand)

Diff c75a7308..a16adbf4: one merge of main a20a472d; by hand only .dispatch/architecture/dispatch-outbox.md, now main's file. Main changes no file of internal/dispatch/outbox, duty, store, events or natsgrant. It changes internal/bus session_consumers.go, session_fresh.go, session_pull.go; internal/testnats/connections.go; cmd/listener; cmd/dispatch/startup_delivery.go and doc.go; internal/dispatch/delivery/intakes.go; internal/dispatch/api (check states, issue status, references); infra/buckets; infra/core/permissions_live_test.go.

| Check | Part | Decision | Reason |
|---|---|---|---|
| c-burst | the test itself at c75a7308, 50 rounds and the control at 504525e2 | carry | no file of the outbox, and nothing the bus's fast batch or single publish uses, changes |
| c-stream | 10 bus stream cases, 2.10.29 listener case | run | internal/bus and the listener change |
| c-stream | its controls | carry | they edit stream.go, which does not change, and tests that do not change |
| c-import | the rule | run | it reads every Go file |
| c-import | its three controls | carry | internal/textcheck does not change |
| c-order | 95 bus window and reply-path cases | run | internal/bus changes |
| c-order | 20 cmd/dispatch cases and the api process beside a refused worker | run | cmd/dispatch changes |
| c-order | the outbox on nats-server 2.10.29 | run | in the same Bazel job |
| c-order | 82 outbox cases, 90 publisher-hold cases, main's 360 other outbox tests | carry | no file of these packages changes; of what they compile, api, delivery and the bus's session consumers change, and none of these tests reaches the changed parts (CarryA16a) |
| c-order | the two-process outbox tests, the floor of each pool, main's kill test | run (was carry) | they start the whole cmd/dispatch server, which changes (CarryA16a) |
| c-order | natsgrant 3, containment 2, aws 3, gcp 2 | carry | no file of natsgrant; in infra only the buckets package and one live test of another subject |
| c-order | roll of two builds, main a20a472d and this head | run (was carry) | both builds are the whole cmd/dispatch server, which changes (CarryA16a) |
| c-order | the stop during a handover | carry | it calls startup.startOutbox directly, which does not change |
| c-order | all planted faults | carry | no function they edit and no test they must fail changes |
