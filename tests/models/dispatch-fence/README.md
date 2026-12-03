# Legion fence

[`fence.qnt`](fence.qnt) models the Legion fence of one Dispatch project (dispatch://INFRA-7307): the step that each transaction of a daemon write takes before its `COMMIT`, and the raise of the fence.
It follows `TransactionStep` and `RaiseFence` in [`legion/fence.go`](../../../packages/envoy/internal/dispatch/legion/fence.go) and `fenceDaemonWrites` and `putLegionFence` in [`api/legion_fence.go`](../../../packages/envoy/internal/dispatch/api/legion_fence.go).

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
`no-epoch-comparison.patch` makes the step pass every epoch, so a write at an older epoch commits after the raise returns.
`read-before-gate.patch` makes the step read the fence before the gate is granted, so a raise can return between the read and the commit, and the write compares its epoch with the fence the raise replaced.
Each fault violates `noOlderCommitAfterRaise`.

Run the model's checks from the repository root:

```sh
go -C tools run ./models/cmd/models run dispatch-fence --depth ci
```

The `ci` and `deep` depths run `typecheck`, `test` and `simulate`, and the faults in `simulate`.
They have no `exhaustive` stage: no TLC run of the model has shown its time at these bounds.
Install the pinned Quint tools as described in [Tools](../README.md#tools) to run `quint` by hand.

The model leaves out a write's transactions after its first, which run the same step at the same epoch, a write that names no epoch, a transaction that wrote nothing, and the refusal of an isolation level other than read committed.
It leaves out the raise's activation lock and its check of the server process registry, the bound on its lock waits (`FENCE_BUSY`), which change no fence, and the projects that share a gate's key.
It does not model fairness, crashes or the PostgreSQL lock queue, whose order only delays a grant.
