# Capability floor

This model checks the protocol of Dispatch's capability floor, which `packages/envoy/internal/dispatch/processes` implements (spec "Floor and consumer interface" and "Target preflight, deployment and rollback").
[`floor.qnt`](floor.qnt) holds the transitions and the properties' predicates.
[`capability_floor.qnt`](capability_floor.qnt) declares the checks: module `capability_floor` at `ci` and module `capability_floor_deep` at `deep`.

## What the model holds

Two keys, `a` and `b`, are raised independently; the floor only grows.
Each key has a predicate, which a write can invalidate, and which the consumer's own work (`backfill`) restores.

Three builds run:

- `old` stands for P0 and F0: it declares no key, never takes the writer gate, records no arrival, and its writes invalidate every key they touch.
- `fa` declares and knows only `a`, as F lacks a consumer's key.
- `fab` declares both keys.

Two server slots hold one process each, with its image, its phase (`off`, `down`, `starting` or `running`), its registry row's freshness (`live`) and its serving readiness (`ready`).
A server's backend runs one transaction at a time: it begins, stops at the pause point, then `GuardWrite` takes the shared writer gate and reads the floor in a fresh statement, and the arrival id is drawn inside the gate's hold.
A write invalidates each key it touches that its build does not know, and each key it knows that was not raised when it read the floor.
So a key-declaring writer also holds the gate: until the key is raised, its writes still invalidate the key's predicate.

A standalone process of build `fa` has no registry row and no discovered instance, so the raise sees it only through its arrival rows.
It connects with its first guarded write, which takes the gate for its own key `a`, and it stops after a failed write.

A raiser runs `RaiseWith`:

1. the commit-safe arrival cut: a try of the exclusive writer gate, where a busy gate spends one of two attempts, that reads the largest committed arrival id;
2. outside every lock, the reconciliation of the arrivals at or below the cut, and `Qualify`;
3. one transaction that tries `registry_lock` and then the exclusive gate, where busy rolls back and retries from the cut; then `VerifyUnderLock`, where an invalid marker also rolls back and retries; then the fresh checks: no open reservation, no Live process lacking a post-raise key, a Live serving-ready process that declares the whole post-raise set, every arrival above the cut reconciled, and no open exit obligation for a process lacking a post-raise key.

An arrival reconciles when its backend declared the keys, or when it is gone: an exited instance's backend, or a disconnected standalone backend.
Positive exit evidence is a stopped process; a lapsed registry row is not.
`VerifyUnderLock` compares the completion record that `Qualify` returned; the model keeps, for each prepared raise, whether an invalidating commit came after its `Qualify`, which is what that comparison decides.

Admission runs under `registry_lock` and refuses a build that lacks a raised key; the trigger refuses an older build the same way, and a refused process leaves no arrival.
A lapsed process keeps running and writing; its rejoin passes admission's check again, and a refused rejoin stops it.
`MarkServing` makes an admitted process serving-ready.

A route replaces one server stop-first, in two preflight steps: `floor check` of the exact target outside every lock, and then `OpenReservation`, which takes `registry_lock` and rereads the floor, so a raise that committed between the two refuses the target.
The reservation records the target and the image it replaces.
The provider carries out the stop and the start later than the route asks for them.
The route closes the reservation once the operation's image is admitted and serving-ready.
A target that fails before readiness keeps the reservation, and the route starts the original image again under the unchanged floor.
The route's caller can stop; the provider operation goes on, no timeout closes the reservation, and a rerun of the same provider operation finds the open reservation and resumes it.
A crash stops a running server, and the provider restarts it with the same image outside any route.

## Configurations

`CONFIGS` gives the initial deployments, each with budgets for the environment's choices: writes, aborts, raises and the raisers allowed, routes, crashes, lapses, failed readiness and stopped callers.
Every database starts with an empty floor and every predicate holding.

At `ci` each deployment gives the budget of one family of races: writers, the standalone writer and the consumer's work; two raisers at once; an older server whose heartbeat lapses; a stop-first route whose target can fail and whose caller can stop; and a crash of the only server.
At `deep` each deployment gives every budget at once, so the families also race each other, beside a server that lacks key `b` or beside an older server.

## Properties

Invariants:

- `raisedKeysQualified`: every raised key's predicate holds.
- `writersDeclareRaised`: every running server and every connected standalone backend declares every raised key.
- `deploymentsDeclareRaised`: while a reservation is open or its provider operation is pending, its target and the image it replaces declare every raised key.
- `raisesHadServingCapacity`: every raise committed while a Live, serving-ready process declared the whole post-raise set.

Progress, under the fairness below:

- `writersFinish`: every open writer transaction ends.
- `raisesEnd`: every raise commits or is refused.
- `reservationsClose`: every open reservation closes.
- `servingResumes`: a Live, serving-ready process that declares every raised key comes back again and again.

Witnesses: both keys raised; `b` raised while `a` is not; a reservation left open by a stopped caller; the original image serving again after a failed target, under the reservation; and a qualified raise, with serving capacity, that meets an open reservation whose target declares its key, which the reservation alone refuses.

## Assumptions

Weak fairness covers the steps the system takes by itself: a writer's gate and commit, a raiser's retries and its transaction, admission, readiness, rejoin and restart, and each provider and route step that follows an operation to settlement or recovery.
Eventual provider resolution: the provider carries out each operation it was given, a stopped route is rerun, and the original image becomes ready once the target's failures are spent.
The environment's choices have budgets and no fairness: a write, a raise or a route starting, an abort, a crash, a lapse, a failed readiness and a caller stopping.
So every behaviour becomes quiescent, and the progress properties say that the protocol then finishes its work.

## Boundary

Crashes of ready servers are not an availability guarantee.
The model lets a crash stop a ready server with no reservation, and it states capacity only at a raise's commit and as `servingResumes`, never as an invariant that a crash would break.

The protocol sees a standalone process only through its arrival rows.
A standalone process of a build that lacks a raised key, started after the raise, or connected before the raise with no committed arrival and first writing after it, writes with no check that names the key.
The model starts the standalone writer only while its build declares every raised key, connects it with its first write and stops it after a failed write, so it leaves those processes out.

The model leaves out exit receipts that arrive later than the stop, the collectors, the 1 s deadline, borrowed readiness, isolation levels, the raise of an unregistered key, and a guard call by a session that knows a key but does not declare it.

## Planted faults

Each patch in [`faults/`](faults/) changes one rule of [`floor.qnt`](floor.qnt):

- `no-key-independence`: raising one key raises the other without its own qualification (`raisedKeysQualified`).
- `writer-fence-omitted`: a writer does not hold the shared gate, so a raise commits between its floor read and its commit (`raisedKeysQualified`).
- `stale-qualification`: `VerifyUnderLock` accepts any qualification, so a write between `Qualify` and the lock survives (`raisedKeysQualified`).
- `exit-evidence-skipped`: a lapsed registry row counts as exit evidence, so a running older server outlives the raise (`writersDeclareRaised`).
- `reservation-expires-when-caller-stops`: a stopped caller closes its reservation while the provider still works (`deploymentsDeclareRaised`).
- `abort-retry-deadlock`: an invalid marker retries without rolling back, so the attempt's locks stay held and a writer waits on the gate forever (`writersFinish`).
- `starting-counted-ready`: an admitted process that is not serving-ready counts as capacity (`raisesHadServingCapacity`).
- `vacuous-zero-live-raise`: the raise requires no serving-ready process, so it commits with none Live (`raisesHadServingCapacity`).
- `raise-during-reserved-work`: the raise ignores open reservations (`deploymentsDeclareRaised`).
- `arrival-above-cut-skipped`: the transaction skips the arrivals above the cut (`writersDeclareRaised`).
- `arrival-out-of-id-order`: the cut does not take the gate, so an arrival drawn before the cut and committed after a higher id falls below the cut unreconciled (`writersDeclareRaised`).
- `reserve-on-stale-floor`: `OpenReservation` uses the floor that `floor check` read before the lock (`deploymentsDeclareRaised`).

The progress fault needs the `exhaustive` stage; the others also show in simulation.

## Run it

From the repository root:

```sh
go -C tools run ./models/cmd/models run capability-floor --depth sim --seed 0x51a7 --samples 10000 --steps 12
```

The `exhaustive` stage needs Java: run it in CI or in a build Job (`tests/models/README.md`, "Build Jobs").

## Reuse

The reading-record model imports `floor` with its own `CONFIGS` and names `tests/models/capability-floor/floor.qnt` in its manifest `inputs`, so it reuses these transitions instead of copying them.
