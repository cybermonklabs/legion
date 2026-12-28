# Dispatch intake model

This model states how a status change a person makes in Dispatch reaches the Legion daemon.
It covers Dispatch's event log and its publisher, the notification stream, the daemon's durable Dispatch consumer and the position it stores, the give-up of a message whose handling keeps failing, the failure sweep, an operator's replay of a give-up, the issue reconcile that reads an issue again from Dispatch where the intake knows it lost an event, and admission's hold of a read while the consumer catches up.

## Files

| File | What it holds |
| --- | --- |
| `dispatch_intake.qnt` | The model, with its environment budget as the constant `BUDGET`. |
| `dispatch_intake_checks.qnt` | The instances the checks run: `dispatch_intake_ci` and `dispatch_intake_deep`. |
| `faults/` | The planted faults and the three defects this model found in today's Go, each a patch of `dispatch_intake.qnt` that breaks the one property the manifest names. |

## The bounds each depth checks

The model's environment is bounded by `BUDGET`, the constant each instance sets: how many status
changes a person makes, how many events Dispatch publishes twice, how many handlings fail, how many
times the consumer is lost, how many messages the retention deletes, how many daemon restarts, and
how many give-ups an operator replays.

| Depth | Bounds | What it takes |
| --- | --- | --- |
| `ci` | 3 writes, 1 failed handling, 1 consumer loss, 1 restart, 1 replay; no second copy or retention deletion | see Results |
| `deep` | the same, with 2 failed handlings, a second copy of one event and one retention deletion | see Results |

The `ci` bounds hold each planted fault's counterexample: the give-up and the gap each need one
failed handling or one consumer loss, the reopen needs three writes, the level re-read needs two
writes of one issue, and the two hold faults need a replay or a late delivery after a held read.
The restart, whose boot listing holds what it reads, is checked at `ci` too. The second copy, the
retention deletion and a second failed handling make the state space too large for the five-minute
`ci` limit, so `deep` checks them.

## What the model states

Two issues, a parent `P` and its child `C`, start open, and the daemon's copies of them are level with Dispatch.
Each model action is one step of one process.

| Model action | Go it states |
| --- | --- |
| `write` | A person's status change in Dispatch, under the parent rule: a parent's close is refused while its child is open, and a child's reopen under a closed parent passes `include_parent`, which moves the parent into work first (`statusChangeRead.steps`, `packages/envoy/internal/dispatch/api/status_change.go`). Each changed row gets an event of its own with its own sequence. |
| `publish` | Dispatch's publisher puts the next event of its log on the stream, once or twice: Dispatch publishes each issue event under both forms of its subject, and both copies reach the Dispatch durable (`intake/consume.go`, `logDuplicate`). |
| `deliver` | The durable consumer delivers its next message once the one before it was acknowledged or naked: the intake handles one delivery at a time (`consumeConsumer`, `consume.go`). |
| `handle` | `readDispatchFact` (`consume.go`) reads the event back and applies the fact as Dispatch stores it. An event already applied is a duplicate (`processed_events`); an event at or below the record's sequence is outdated and changes nothing (`Engine.dispatchIssue`, `workflow/engine_dispatch.go`, `record.Outdated`). |
| `handlingFails` | A failed handling is recorded as an open failure (`recordFailure`, `intake/giveup.go`) and the message is naked. |
| `giveUp` | A message that failed to the bound is given up (`consumerRun.failed`, `giveup.go`), its position recorded, and the issue reconcile is told its issue (`wakeOnGiveUps`, `giveup.go`; the daemon's `wakeIssueReconcile`, `daemon/issue_reconcile.go`). |
| `sweep` | The failure sweep gives up an open failure the consumer moved past (`failureSweep`, `giveup.go`) and tells the reconcile its issue. |
| `replay` | The operator's or the controller's replay of a give-up (`legion intake replay`, `GiveUps.Replay`, `intake/replay.go`), through the same read-back and apply. A replay of an issue admission holds a row of waits for that row's release (`replayWaits`): `GiveUps.Replay` answers it failed with `intake.ReplayHeldError` and leaves the give-up open (cybermonklabs/legion#10366). |
| `dropConsumer`, `createConsumer` | The consumer goes from the server and is made again (`createConsumer`, `consume.go`): at the stored position, or at the next message when the daemon stores none. A consumer made at the next message, or at a position the stream deleted, tells the reconcile to read every issue (`toldOfGap`, `consume.go`; `wakeIssueRelist`, `issue_reconcile.go`). |
| `expire` | The stream's retention deletes its oldest message while no consumer reads it. |
| `reconcile`, `release` | One pass of the issue reconcile (`reconcileOwed`, `issue_reconcile.go`, and `reconcileIssues`) reads each owed issue's row, or every issue's, and applies each row the reading has run past through the listing. Admission applies such a row at once when the Dispatch consumer has reached the last message stored on its own subjects, the only ones that the model's stream holds. Otherwise it applies a level row at once (`summaryLevel`) and holds a row that moves the copy's status for the consumer to catch up (`applySummary` with hold set, and `holdDeferred`), which `release` then applies. The Go also keeps a level row's key in its hold, for the decisions that wait on the consumer (a promotion, an adoption); the model has no such decision, so it keeps no held row for a level read. The daemon has seen every row it read, held or not. |
| `restart` | A daemon restart: what the reconcile owed and admission held was in memory and is lost, and the boot listing reads every issue (`relistCovered`, `issue_reconcile.go`). The boot listing's rows carry no links, so while the Dispatch consumer is behind its stream admission holds every row behind the record unapplied, level or not (`applySummary` with hold set and no `LinksKnown`, cybermonklabs/legion#10366 at `a6261320`), and the events the stream holds of that issue apply in their order before the release. A recovery's listing carries no links either and holds the same way; the model states the boot's. The server keeps the consumer and its unacknowledged messages. What the daemon has seen of an issue is then what its record holds. |

## Properties

| Property | Kind | Claim |
| --- | --- | --- |
| `everyChangeReaches` | hold | Every status change Dispatch commits, a reopen's ancestors included, reaches the daemon: once nothing is left to read, the daemon's copy of each issue shows Dispatch's status. |
| `appliedOnce` | hold | No event changes the daemon's copy twice, and no event changes it after the daemon has seen Dispatch hold a later sequence of that issue, with two named exceptions, both an event the stream delivers while admission holds a row of that issue that waits for those events: an issue reconcile's row that moves the copy (the events carry the move's author), and any row of the boot's or a recovery's listing (the listing carries no links, and a record moved to its sequence would fence the events that carry them). In both, the events apply in their order before the row, as live delivery would apply them. An issue reconcile's level row is applied at once and supersedes the events behind it, so an event applied behind one moves the copy back through a state Dispatch has left. The model's record has no phase; in the Go such an event can stop a running root that no later event starts again, which is why it counts. |
| `reopenReached` | witness | A reopen under a closed parent moved both rows, and both copies show them open again. |
| `giveUpRepaired` | witness | After a give-up, the reconcile made each copy level with Dispatch's row. |

"Nothing is left to read" (`quiet`) means: Dispatch published its whole log, the consumer exists and delivered every message, none is unacknowledged, no open failure waits for the sweep, and the reconcile owes no read.
A given-up message that waits for a replay nobody owes does not count.

## Planted faults and the defects found

| Fault | What it removes | Property it breaks |
| --- | --- | --- |
| `give-up-without-re-read` | A give-up tells the reconcile nothing. | `everyChangeReaches` |
| `gap-without-re-read` | A consumer made past a gap tells the reconcile nothing. | `everyChangeReaches` |
| `ancestor-without-event` | A reopen under a closed parent moves the parent with no event of its own. | `everyChangeReaches` |
| `level-re-read-keeps-the-sequence` | The reconcile on `main`: a row past the record with the same status, label and parent is not stale (`issueStale`, `issue_reconcile.go`), so nothing is written and the record keeps its old sequence. | `appliedOnce` |
| `held-level-row` | Admission holds a level row for the Dispatch consumer, unapplied, as it holds a row that moves the copy: the window at cybermonklabs/legion#10366's first head. | `appliedOnce` |
| `replay-while-held` | A replay applies while admission holds a newer row of its issue, as `GiveUps.Replay` did on `main`: it passes the handlers' fence of the record's sequence alone (`Engine.dispatchIssue`, `engine_dispatch.go`). | `appliedOnce` |

`level-re-read-keeps-the-sequence`, `held-level-row` and `replay-while-held` are each the Go as this model found it, not only planted faults.
cybermonklabs/legion#10366 changes each for the issue reconcile's own reads, and replays each counterexample there as a Go test against the real reconcile, the real give-up replay and a Dispatch stand-in; here each fault is the regression check of that change.
It does not change the boot's or a recovery's listing: they still hold a level row unapplied, and that is `appliedOnce`'s named second exception, not a fix. Its cost: a person's earlier move that a later one undid applies from the stream and the later one undoes it, as live delivery would (`TestAQueuedMoveALevelReadPassedStopsNothing` in #10366 shows the same cost for a read that does not hold). Applying a level boot row at once would need the boot listing to read each row's links.

- `level-re-read-keeps-the-sequence`: a person moves `P` to backlog and back to todo; the reconcile reads `P` as todo at sequence 3, finds it level and writes nothing; the backlog event, delivered late or replayed from its give-up, is above the record's sequence 1, applies, and stops the issue while Dispatch shows todo. The rule the checks pass moves a level record's sequence up to the row's, with the row's title, rank and priority.
- `held-level-row`: the same, with the Dispatch consumer behind its stream, so admission holds the issue reconcile's level row and the record keeps sequence 1 until the release. The rule the checks pass applies the issue reconcile's level row at once; the boot's listing still holds its rows, as above.
- `replay-while-held`: a row that moves the copy (a person's done and then their todo, both given up) is held while the consumer is behind its stream, and the operator replays the done's give-up meanwhile; the done applies above the record's old sequence and closes the issue, and the release then applies the todo to a closed issue. The rule the checks pass has the replay wait for the release.

## Assumptions

### Clock

The model has no clock.
It orders events and nothing else: the give-up's hour and delivery count (`giveUpDue`), the nak delays, the sweep's interval and the stream's 72-hour retention are each one action that may happen at any point.
So every order of those steps is checked, also orders that the real timings make unlikely.

### Delivery

- Dispatch commits each event in its log before it publishes it, and publishes the log in order, each event once or twice.
- The stream keeps every published message until its retention deletes it. Retention deletes the oldest message first, and only while no consumer exists.
- A consumer that exists is never 72 hours behind its stream. No Go detects a message the retention deleted ahead of a live consumer's cursor; JetStream passes over it with no signal. This model does not check that case.
- A delivered message is acknowledged after its handling commits, or naked, or given up. A message given up is not delivered again.
- Dispatch's read-back answers the event as Dispatch stores it; the model does not state a read-back that answers "not stored" for an event Dispatch does store.

### Recovery

- A consumer made again starts at the daemon's stored position, the last message it applied or gave up, and delivers that message again; one with no stored position starts at the next message.
- The open failures are kept in Postgres and survive a restart; the issue reconcile's owed reads and admission's held rows are kept in memory and are lost at a restart, and the boot listing reads every issue in their place.
- The reconcile reads Dispatch's row and applies it, or holds it, in one step: a row it reads is applied before any event that comes after the read. The Go reads the rows and then applies them in a transaction of its own; the transaction's own check (`reconcileIssues`, `issue_reconcile.go`) is the model's single step.
- A held row is released once the consumer covers the target captured for the listing.
  `DispatchTarget` takes the last message stored on the Dispatch consumers' filters.
  A daemon without scoped intake uses the stream's last sequence if it cannot confirm that target.
  `DispatchPosition` uses the acknowledgement floor and, with no acknowledgements outstanding, the reported delivery position.
  A one-replica consumer can skip unrelated messages during a pull without advancing its reported delivery position.
  If a quiet consumer's reported position falls short, the daemon samples the stream tail before creating a short-lived probe consumer on the stream leader with the same filters.
  The probe identifies the latest matching stored message.
  Scoped intake combines the lane positions by taking the lowest coverage.
  A quiet observation applies only through its sampled tail and can be reused for the same consumer and filters.
  The model represents coverage as `caughtUpTo` and has no separate action for inspecting the store.
- A replay checks admission's hold and applies its event in one step (`replay` with `replayWaits`). The Go does not: `GiveUps.Replay` reads the hold from admission's memory, outside the fact's transaction (`intake/replay.go`, the `Records.Held` check in `replayOne`), so the hold can change between the check and the apply. This is a known window the model does not check, and it is left open. A release in between refuses a replay that needs no refusing, and the operator's next replay applies it. A listing that holds the issue in between lets the replay through above the record's old sequence, which is `replay-while-held` for that interval. The refusal is explicit and nothing is lost; closing the window would need the hold kept in Postgres, for a race nobody has seen happen.

## What the model leaves out

Parents moved between issues, projects, and every event kind but a status change: a title, a rank and a priority are stated only as what a level row carries, not as moves of their own.
Two issues bound each behaviour; `BUDGET` bounds the writes, copies, failures, consumer losses, retention deletions, restarts and replays.
The GitHub and wake consumers.

## Run it

From the repository root, with the pinned tools on `PATH` (see [Tools](../README.md#tools)):

```sh
go -C tools run ./models/cmd/models run dispatch-intake --depth ci
```

With `MODELS_JAVA=1`, the run checks each property and fault in TLC as well.

## Results

`models run dispatch-intake --depth ci --enforce-limit` with `MODELS_JAVA=1`, at the bounds above:
85.2 s of wall time against the five-minute limit, all 13 checks passing.
TLC decides both holds over 702,673 states in 64.3 s, simulation reaches both witnesses, and
each of the six faults is caught in simulation within 4.7 s.

`models run dispatch-intake --depth deep` with `MODELS_JAVA=1`: all 13 checks pass in 1440.5 s.
TLC decides both holds over 34,408,004 states in 1080.5 s, simulation of 200,000 samples reaches
both witnesses, and each of the six faults is caught within 3.5 s.

The `deep` run bounds each transpile at 2 minutes and each fault's TLC search at 15 minutes, so the
run fits the hosted deep runner when every command takes its full bound (272.5 of the 273 minutes
the fit rule allows, at `--jobs 4`). The holds and witnesses keep the 30-minute default. A fault
that simulation misses gets 15 minutes of TLC, about half the 30 minutes the default allowed.
