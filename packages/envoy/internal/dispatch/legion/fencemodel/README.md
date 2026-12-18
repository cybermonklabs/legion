# Legion fence

[`fence.qnt`](fence.qnt) models the Legion fence of one Dispatch project: the step that each transaction of a daemon write takes before its `COMMIT`, and the raise of the fence.
It follows `TransactionStep` and `RaiseFence` in [`legion/fence.go`](../fence.go) and `fenceDaemonWrites` and `putLegionFence` in [`api/legion_fence.go`](../../api/legion_fence.go).

The state is the project's committed fence, one daemon write at each epoch from 1 to 3, and one raise to each epoch from 1 to 3.
A write passes the first check only at the fence's own epoch, as `judgeLegionEpoch` passes it.
Its step then takes the gate shared, granted only while no raise holds it exclusively, reads the fence in a later step, and compares: the transaction commits where its epoch is at or above the fence it read, and rolls back otherwise.
Either end releases the gate.
A raise to an epoch at or below the fence returns at once, as `putLegionFence` answers it.
Any other raise waits for the gate exclusively, granted only while no write holds it shared, then writes its epoch where it is above the fence, commits and returns.
Each write records the highest epoch of the raises that had returned when it committed.

`noOlderCommitAfterRaise` checks that no write whose epoch is below a returned raise's epoch commits after that raise returns.
`raiseWaitsForTheWriteTest` runs a write at epoch 1 that holds the gate when the raise to 2 asks: the raise waits, and returns after the write commits.
`theWriteAfterTheRaiseRollsBackTest` runs the raise to 2 holding the gate before that write takes it: the write reads the raised fence and rolls back.

## The replay

[`replay_test.go`](replay_test.go) keeps the model in step with the code: `fenceCodeAgrees` is its `go_test` property.
`TestTheFenceCodeAgreesWithItsModel` generates traces of `fence.qnt` with the pinned Quint and replays each step against the fence's code on PostgreSQL.
A write's transaction writes a row and commits under `TransactionStep` in the store pool's fence slot (`store.WithFenceStep`), and its hook holds a passed step between the gate and its `COMMIT` until the model finishes the write.
A raise runs `RaiseFence`, whose hook holds it between the gate and its commit until the model commits it.
After each step the test compares the model's fence, writes and raises with the fence the code reads, the rows that committed, the step's verdicts and counts, `RaiseFence`'s answers, and the gate's holders in `pg_locks`.
A trace holds only the steps the model took, so where the model holds a write or a raise back from the gate that the code holds too, the test probes that the code's step queues for the gate rather than passing it.
It fails unless its traces reach a committed write, a refused write, a raise answered at once, a raise that moved the fence, a raise that read the fence again under the gate and changed nothing, and both probes.

The models command passes the depth's seeds and its count of traces per seed (`LEGION_MODEL_SEEDS`, `LEGION_MODEL_CASES`).
A run of the test by name with `go test` uses one seed and 24 traces.
It needs `DISPATCH_TEST_DATABASE_URL` and the pinned Quint, as [Tools](../../../../../../tests/models/README.md#tools) says.

## Planted faults

- `no-epoch-comparison.patch` makes the model's step pass every epoch, so a write at an older epoch commits after the raise returns.
- `read-before-gate.patch` makes the model's step read the fence before the gate is granted, so a raise can return between the read and the commit, and the write compares its epoch with the fence the raise replaced.
- `go-no-epoch-comparison.patch` makes `TransactionStep` pass every epoch, so the code commits a write that the model rolls back.

The first two violate `noOlderCommitAfterRaise`, and the third `fenceCodeAgrees`.

## Depths

Run the model's checks from the repository root:

```sh
go -C tools run ./models/cmd/models run dispatch-fence --depth ci
```

The `ci` depth runs `typecheck`, `test`, `simulate`, `exhaustive` (TLC over every reachable state, with `MODELS_JAVA=1`), the replay, and each fault, within its 5-minute limit.
`formal_model_dispatch_fence` in this directory runs it on each pull request that changes the model, the replay or the fence's code, and on the daily scheduled run, which runs every test.
The `deep` depth simulates longer traces, replays four seeds of 100 traces, and gives TLC two workers.

The model leaves out a write's transactions after its first, which run the same step at the same epoch, a write that names no epoch, a transaction that wrote nothing, and the refusal of an isolation level other than read committed.
It leaves out the raise's activation lock and its check of the server process registry, the bound on its lock waits (`FENCE_BUSY`), which change no fence, and the projects that share a gate's key.
It does not model fairness, crashes or the PostgreSQL lock queue, whose order only delays a grant.
