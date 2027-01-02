# Role epoch

This model states Envoy's one-holder rule for role claims as a fencing guarantee.
Each role claim carries a holder epoch, a reading of one clock that only goes forward.
A change of holder raises it: a claim by another session, by another process of the holder's session, a claim that names no process, a claim over one that names none, and an adoption of such a claim by a process of its session; so does the raise operation after a restore, below.
A claim by the holder itself, a renewal, a presence write, a read and a hand-back mark keep it.
A raise takes the first clock reading above the epoch E of the record it replaces: the standing claim's, or a delete marker's, which a release and a reap leave with the claim's epoch.
A restore of an older copy of the store and a new role bucket come after a clock reading above each epoch given before them (the clock condition).
After a restore Envoy serves nothing until the raise operation has given each standing claim a raise.

Each destination (Dispatch and the daemon) keeps the highest epoch of each role.
Its read of Envoy's epoch for a request and its commit of the request's effect are two steps, so a claim can land between them.
The commit refuses an effect older than the stored epoch or than the epoch the request read, and raises the stored epoch in the same step.
Each Envoy route on the list of role effects commits by a conditional write on the claim it read, and refuses an effect whose epoch is below the claim's.

The state is each role's record (nothing, a claim, or a marker with its epoch), the copy a restore brings back, the clock, the phase (`serving`, or `restored` before the raise), every epoch given to each role (which no restore resets), the raises, the claims Envoy answered, and for each destination and role its stored epoch, its requests in flight with the epoch each read, and the effects it committed.
The model has two roles, two sessions, two processes and two destinations, and the clock stops at `MAX_CLOCK`.

Properties:

- `noFormerHolderAfterTheNewHoldersFirstCommit`: for each role and destination, no effect of a former holder commits after the new holder's first effect committed there.
- `noFormerHolderAtAnEnvoyRouteAfterTheAnswer`: at each Envoy route on the list, no effect of a former holder commits after Envoy answered the new holder's claim.
- `epochNeverRepeatsOrFalls`: the epochs given to a role rise strictly, after a restore too, and while Envoy serves, a role's standing claim carries the latest of them.

A holder's tenure is the place of its epoch among the epochs given to its role, so the first two properties order holders by when Envoy gave each its epoch, not by the epochs a destination compares.

Witnesses:

- `holderChanged`: a role passed from one holder to another.
- `restoredAndRaised`: the raise lifted a restored claim from an epoch below one given after the copy.
- `refusedByTheEpochItRead`: a destination still stores the former holder's epoch, the former holder's request read the new epoch from Envoy, no effect of the new epoch has committed there, and the destination refuses the former holder's effect.
- `formerHolderCommitsInsideOneRead`: the one gap the properties above allow, a former holder's effect that commits at a destination after Envoy answered the new claim, in a request that read Envoy before that claim landed and before the new holder's first effect committed there.

The `run` definitions in `role_epoch.qnt` reach each witness with a fixed sequence of actions.

Planted faults, each applied alone with `git apply -p1` from the repository root:

- `destination-skips-check.patch`: the destination commits without comparing epochs, which breaks `noFormerHolderAfterTheNewHoldersFirstCommit`.
- `destination-keeps-stale-epoch.patch`: the destination commits without raising its stored epoch, which breaks `noFormerHolderAfterTheNewHoldersFirstCommit`.
- `restore-without-raise.patch`: Envoy serves a restored store with no raise, which breaks `epochNeverRepeatsOrFalls`.

`modelHoldsAndEachFaultBreaksIt` selects two Go tests.
[`TestTheOneHolderModelHolds`](../../../packages/envoy/modelreplay/roleepoch/role_epoch_model_test.go) uses fixed-seed traces and checks each property on every state of every trace, the step rule (a presence write, a renewal, a read and a hand-back mark leave each role's epoch as it was), the read rule (a commit of an effect older than the epoch its request read is refused and commits nothing, whatever the destination stored) and that the traces reach each witness.
[`TestEachPlantedFaultBreaksTheOneHolderModel`](../../../packages/envoy/modelreplay/roleepoch/role_epoch_model_test.go) applies each fault to a separate copy of this directory, runs Quint on the copy and requires a trace that breaks the fault's property.
The Bazel targets generate archives from `role_epoch.qnt` for the positive Go check and store replay. The separate `models run` fault checks also apply each patch and require Quint to report a violation of its named property.
`epochCodeAgrees` is [`TestTheRoleEpochCodeFollowsTheOneHolderModel`](../../../packages/envoy/modelreplay/roleepoch/role_epoch_replay_test.go), which replays the traces against the store on an in-process NATS server, with a clock the trace sets, and compares each epoch with the model's.
All three are Go checks of this model's manifest entry, so the `formal-models (role-epoch)` leg of the `formal-models` job runs them with the pinned Quint.
Install the pinned Quint tools as described in [Tools](../README.md#tools), then run from `packages/envoy`:

```sh
go test $(scripts/nats-server-stamp.sh) -count=1 -v -run '^(TestTheOneHolderModelHolds|TestEachPlantedFaultBreaksTheOneHolderModel|TestTheRoleEpochCodeFollowsTheOneHolderModel)$' ./modelreplay/roleepoch/
```

The model leaves out the renewal that states no process, the time a claim's renewal lapses (a reap frees the claims of a session that no longer runs and the claims handed back), the marker purge, two listeners' clocks (one clock stands for both, which the clock condition bounds), both listener builds running together, and the write across a new creation of the bucket, which is left open.
An Envoy route's effect is recorded as committed or refused and does not change the claim; the claim's own renewal, hand-back mark and release are separate actions.
