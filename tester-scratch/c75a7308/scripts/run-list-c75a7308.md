# Run or carry at c75a7308 (from 504525e2, whose whole round passed)

Diff 504525e2..c75a7308: ce0745fb (outbox/lease.go: wakeOnConnectionChange and its call in Run; one new test in outbox/lease_test.go) and main d9a8040c (no file of internal/dispatch/outbox, internal/bus, internal/dispatch/duty, internal/dispatch/store, internal/testnats, natsgrant or infra; in cmd/dispatch only BUILD.bazel; internal/contracts gains the body kind; internal/dispatch/docs changes; cmd/listener one test file; eventline is new).

| Check | Part | Decision | Reason |
|---|---|---|---|
| c-burst | pod test TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond | run once, among the outbox cases | the outbox package changed |
| c-burst | 25 rounds in turn with b7d50adb, and the window-1 control (3 rounds) | carry | the change acts only when the NATS connection changes; the test's connection does not change after its start |
| c-stream | bus tests (10 stream, 95 window) and their controls | carry | no file of internal/bus changed; of what it compiles only internal/contracts changed (the GitHub body kind) |
| c-stream | the listener on nats-server 2.10.29 (legacycap) | run | the test runs listener code, which main changed |
| c-import | TestOnlyTheBusImportsOrbit | run | it reads every Go file |
| c-import | its three controls | carry | the rule's own code did not change |
| c-order | outbox (82 with the new test), publisher hold (90), cmd/dispatch (20 and 1), main's other outbox tests, two-process outbox tests | run | they compile outbox/lease.go |
| c-order | the outbox on nats-server 2.10.29 | run | same |
| c-order | roll between two real builds, main d9a8040c as the older one | run | same |
| c-order | the stop during a handover on Dispatch's own wiring (z0) | run | same |
| c-order | natsgrant (3), containment (2), aws (3), gcp (2) | carry | no file of natsgrant or infra changed |
| c-order | planted faults z1, k1 to k4, j01, c22, x01, r1, r2 and the 48 older ones | carry | none edits wakeOnConnectionChange or Run, and no test that must fail changed |
| c-order | new planted faults w1 (signal before the take) and w2 (first take inside the goroutine) | run | they are the repair taken out |
