# Legion fence

[`fence.qnt`](fence.qnt) models the Legion fence of one Dispatch project: the step that each transaction of a daemon write takes before its `COMMIT`, and the raise of the fence.
It follows `TransactionStep` and `RaiseFence` in [`legion/fence.go`](../fence.go) and `FenceDaemonWrites` in [`api/legion/legion_fence.go`](../../api/legion/legion_fence.go) and `PutLegionFence` in [`api/core/requestkit/legion_fence.go`](../../api/core/requestkit/legion_fence.go).

The state is the project's committed fence, one daemon write at each epoch from 1 to 3, and one raise to each epoch from 1 to 3.
A write passes the first check only at the fence's own epoch, as `JudgeLegionEpoch` passes it.
Its step then takes the gate shared, granted only while no raise holds it exclusively, reads the fence in a later step, and compares: the transaction commits where its epoch is at or above the fence it read, and rolls back otherwise.
Either end releases the gate.
A raise to an epoch at or below the fence returns at once, as `RaiseFence` answers it from its read of the fence before its first lock; a raise that returned may be sent again, as a daemon repeats a raise, and returns at once.
Any other raise waits for the gate exclusively, granted only while no write holds it shared, then writes its epoch where it is above the fence, commits and returns.
Each write records the highest epoch of the raises that had returned when it committed.

`noOlderCommitAfterRaise` checks that no write whose epoch is below a returned raise's epoch commits after that raise returns.
`raiseWaitsForTheWriteTest` runs a write at epoch 1 that takes the gate once the raise to 2 has asked: the raise waits, and returns after the write commits.
`theWriteAfterTheRaiseRollsBackTest` runs the raise to 2 holding the gate before that write takes it: the write reads the raised fence and rolls back.

## The replay

[`replay_test.go`](replay_test.go) keeps the model in step with the code: `fenceCodeAgrees` is its `go_test` property.
Its Bazel target, `fencemodel_test`, is the inner test binary of `formal_model_dispatch_fence` (a `go_test_binary` tagged `ci-inner`, [`defs.bzl`](defs.bzl)); it is no test target, so the replay runs only inside the model's run.
`TestTheFenceCodeAgreesWithItsModel` generates traces of `fence.qnt` with the pinned Quint and replays each step against the fence's code on PostgreSQL.
The raise's request runs `RaiseFence`, as the raise route calls it; the first check is the API's request check, which the model's guard follows, and the test opens the write the model's check passed.
A write's transaction writes a row and commits under `TransactionStep` in the store pool's fence slot (`store.WithFenceStep`), and its hook holds a passed step between the gate and its `COMMIT` until the model finishes the write.
A raise that `RaiseFence` does not answer at once is held by its hooks before its first lock until the model grants it the gate, and between the gate and its commit until the model commits it.
After each step the test compares the model's fence, writes and raises with the fence the code reads, the rows that committed, the step's verdicts and counts, `RaiseFence`'s answers, and the gate's holders in `pg_locks`.
A trace holds only the steps the model took, so where the model holds a raise back from the gate that the code holds too, the test probes that a `RaiseFence` of its own to that raise's epoch queues for the gate rather than taking it, where that epoch is above the committed fence (at or below it, a raise the model asks then returns at once, as `RaiseFence` does).
Before the model commits a raise, the test queues calls of its own behind it, each of which must show in `pg_locks` waiting for the gate: a write's transaction at the epoch of each write the model holds back from the gate, and, where the raise moves the fence, a `RaiseFence` to its epoch.
Once the raise commits they go through, and each must read the fence the raise wrote: a refused write names that fence, a passed write is at or above every returned raise, and the second raise changes nothing.
These calls stay out of the model's own steps, since PostgreSQL grants a released lock in queue order and the model in any order.
It fails unless its traces reach a committed write, a refused write, raises answered at once below the fence and at its own epoch, a raise that moved the fence, a raise that read the fence again under the gate and changed nothing, a raise probed behind the gate, and a write and a raise queued behind a raise that moved the fence.

A raise's originating database failure before a comparison makes the replay unavailable, not a counterexample that catches a planted fault.
`RaiseHooks.SetupFailed` distinguishes initial fence reads, transaction starts, activation setup and registry reads from gate and epoch disagreements.
Busy and earlier-build refusals, observed gate or queue disagreements, and post-gate commit failures remain comparisons.
The model target first runs `TestReplayRaiseSetupFailures` and `TestReplayRaiseControl` once with its unpatched replay binary and the same PostgreSQL service.
It checks that both tests exist and stops before the model pipeline if either fails.
The manifest selects only `TestTheFenceCodeAgreesWithItsModel`, so baseline-only regression assertions never run against a planted fault.

The models command passes the depth's seeds and its count of traces per seed (`LEGION_MODEL_SEEDS`, `LEGION_MODEL_CASES`).
A run of the test by name with `go test` takes `-tags testhooks`, since the hooks are compiled only with it, and uses one seed and 24 traces of 32 steps.
It needs `DISPATCH_TEST_DATABASE_URL` and the pinned Quint, as [Tools](../../../../../../tests/models/README.md#tools) says.

## Planted faults

- `no-epoch-comparison.patch` makes the model's step pass every epoch, so a write at an older epoch commits after the raise returns.

- `read-before-gate.patch` makes the model's step read the fence before the gate is granted, so a raise can return between the read and the commit, and the write compares its epoch with the fence the raise replaced.

- `go-no-epoch-comparison.patch` makes `TransactionStep` pass every epoch, so the code commits a write that the model rolls back.

- `go-step-reads-before-gate.patch` makes `TransactionStep` read the fence in a statement that it sends before the one that takes the gate, so the read's snapshot is taken before it waits for the gate, and a write queued behind a raise compares its epoch with the fence the raise replaced.

- `go-raise-reads-before-gate.patch` makes `RaiseFence` read the fence before it takes the gate, so a raise to the same epoch queued behind a raise that moves the fence fails.

- `go-raise-at-fence-waits.patch` makes `RaiseFence` answer at once only a raise below the fence it reads, so a raise at the fence's own epoch goes on to the gate, where the model returns at once.

The first two violate `noOlderCommitAfterRaise`, and the four others `fenceCodeAgrees`.
Bazel builds the replay once for each of the four, `fencemodel_test_<fault>`, linked against the fence's library with that patch applied, and the models command runs that binary for the fault: [`defs.bzl`](defs.bzl) builds those binaries and the `faults` object of the target's `MODELS_GO_TEST_BINARY` from the one list of faults in [`BUILD.bazel`](BUILD.bazel).

## Depths

Run the model's checks from the repository root through its Bazel target, which supplies Quint, its evaluator, Apalache and Java, and starts a PostgreSQL server of its own for the replay:

```sh
bazel test //packages/envoy/internal/dispatch/legion/fencemodel:formal_model_dispatch_fence
```

The `ci` depth runs `typecheck`, `test`, `simulate`, `exhaustive` (TLC over every reachable state, with `MODELS_JAVA=1`), the replay, and each fault, within its 5-minute limit.
`formal_model_dispatch_fence` in this directory runs it: a small test that is not manual, so a pull request's `ci` job runs it when the change edits the model, its replay or a package that the required selection maps to the model, with a Postgres server of its own (`services = ["postgres"]`, `bazel/go/services.bzl`), which gives the replay `DISPATCH_TEST_DATABASE_URL`.
The `deep` depth simulates longer traces, replays four seeds of 100 traces, and gives TLC two workers.

The model leaves out a write's transactions after its first, which run the same step at the same epoch, a write that names no epoch, a transaction that wrote nothing, and the refusal of an isolation level other than read committed.
It leaves out the raise's activation lock and its check of the server process registry, the bound on its lock waits (`FENCE_BUSY`), which change no fence, and the projects that share a gate's key.
It does not model fairness, crashes or the PostgreSQL lock queue, whose order only delays a grant.
