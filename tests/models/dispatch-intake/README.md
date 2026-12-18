# Dispatch intake model

This model states how a status change a person makes in Dispatch reaches the Legion daemon.
It covers Dispatch's event log and its publisher, the notification stream, the daemon's durable Dispatch consumer and the position it stores, the give-up of a message whose handling keeps failing, the failure sweep, and the issue reconcile that reads an issue again from Dispatch where the intake knows it lost an event.

## Files

| File | What it holds |
| --- | --- |
| `dispatch_intake.qnt` | The model, with its environment budget as the constant `BUDGET`. |
| `dispatch_intake_checks.qnt` | The instances the checks run: `dispatch_intake_ci` and `dispatch_intake_deep`. |
| `faults/` | The planted faults and today's defect, each a patch of `dispatch_intake.qnt` that breaks the one property the manifest names. |

## The bounds each depth checks

The model's environment is bounded by `BUDGET`, the constant each instance sets: how many status
changes a person makes, how many events Dispatch publishes twice, how many handlings fail, how many
times the consumer is lost, how many messages the retention deletes, how many daemon restarts, and
how many give-ups an operator replays.

| Depth | Bounds | What it takes |
| --- | --- | --- |
| `ci` | 3 writes, 1 failed handling, 1 consumer loss; no second copy, retention deletion, restart or replay | 33 s wall (TLC over 89,944 states) |
| `deep` | the same, with a second copy of one event, one retention deletion, one restart and one replay | the `deep` profile's own bounds |

The `ci` bounds hold each planted fault's counterexample: the give-up and the gap each need one
failed handling or one consumer loss, the reopen needs three writes, and the level re-read needs two
writes of one issue. The second copy, the retention deletion, the restart and the replay make the
state space too large for the five-minute `ci` limit, so `deep` checks them.

## What the model states

Two issues, a parent `P` and its child `C`, start open, and the daemon's copies of them are level with Dispatch.
Each model action is one step of one process.

| Model action | Go it states |
| --- | --- |
| `write` | A person's status change in Dispatch, under the parent rule: a parent's close is refused while its child is open, and a child's reopen under a closed parent passes `include_parent`, which moves the parent into work first (`packages/envoy/internal/dispatch/api/status_change.go:312-325`). Each changed row gets an event of its own with its own sequence. |
| `publish` | Dispatch's publisher puts the next event of its log on the stream, once or twice: Dispatch publishes each issue event under both forms of its subject, and both copies reach the Dispatch durable (`intake/consume.go`, `logDuplicate`). |
| `deliver` | The durable consumer delivers its next message once the one before it was acknowledged or naked: the intake handles one delivery at a time (`consumeConsumer`, `consume.go:979`). |
| `handle` | `readDispatchFact` (`consume.go:1573-1638`) reads the event back and applies the fact as Dispatch stores it. An event already applied is a duplicate (`processed_events`); an event at or below the record's sequence is outdated and changes nothing (`workflow/engine_dispatch.go:108`, `record.Outdated`). |
| `handlingFails` | A failed handling is recorded as an open failure (`recordFailure`, `intake/giveup.go:423`) and the message is naked. |
| `giveUp` | A message that failed to the bound is given up (`consumerRun.failed`, `giveup.go:371`), its position recorded, and the issue reconcile is told its issue (`wakeOnGiveUps`, `giveup.go:524-548`; the daemon's `wakeIssueReconcile`, `daemon/issue_reconcile.go:56-64`). |
| `sweep` | The failure sweep gives up an open failure the consumer moved past (`failureSweep`, `giveup.go:584-700`) and tells the reconcile its issue. |
| `replay` | The operator's or the controller's replay of a give-up (`legion intake replay`, `GiveUps.Replay`, `intake/replay.go:131`), through the same read-back and apply. |
| `dropConsumer`, `createConsumer` | The consumer goes from the server and is made again (`createConsumer`, `consume.go:622-659`): at the stored position, or at the next message when the daemon stores none. A consumer made at the next message, or at a position the stream deleted, tells the reconcile to read every issue (`toldOfGap`, `consume.go:632` and `:656`; `wakeIssueRelist`, `issue_reconcile.go:69-74`). |
| `expire` | The stream's retention deletes its oldest message while no consumer reads it. |
| `reconcile`, `release` | One pass of the issue reconcile (`reconcileOwed`, `issue_reconcile.go:98-135`, and `reconcileIssues`, `:248-367`) reads each owed issue's row, or every issue's, and applies each row the reading has run past through the listing. Admission applies such a row at once when the Dispatch consumer has reached the stream's last message, and otherwise holds it for the consumer to catch up (`admit.go:1590`, `:1773-1775` and `holdDeferred`), which `release` then applies. |
| `restart` | A daemon restart: what the reconcile owed was in memory and is lost, and the boot listing reads every issue (`relistCovered`, `issue_reconcile.go:79-83`). The server keeps the consumer and its unacknowledged messages. |

## Properties

| Property | Kind | Claim |
| --- | --- | --- |
| `everyChangeReaches` | hold | Every status change Dispatch commits, a reopen's ancestors included, reaches the daemon: once nothing is left to read, the daemon's copy of each issue shows Dispatch's status. |
| `appliedOnce` | hold | No event changes the daemon's copy twice, and no event changes it after the daemon has seen Dispatch hold a later sequence of that issue. |
| `reopenReached` | witness | A reopen under a closed parent moved both rows, and both copies show them open again. |
| `giveUpRepaired` | witness | After a give-up, the reconcile made each copy level with Dispatch's row. |

"Nothing is left to read" (`quiet`) means: Dispatch published its whole log, the consumer exists and delivered every message, none is unacknowledged, no open failure waits for the sweep, and the reconcile owes no read.
A given-up message that waits for a replay nobody owes does not count.

## Planted faults and today's defect

| Fault | What it removes | Property it breaks |
| --- | --- | --- |
| `give-up-without-re-read` | A give-up tells the reconcile nothing. | `everyChangeReaches` |
| `gap-without-re-read` | A consumer made past a gap tells the reconcile nothing. | `everyChangeReaches` |
| `ancestor-without-event` | A reopen under a closed parent moves the parent with no event of its own. | `everyChangeReaches` |
| `level-re-read-keeps-the-sequence` | Today's reconcile: a row past the record with the same status, label and parent is not stale (`issueStale`, `issue_reconcile.go:147-153`), so nothing is written (`:307-316`) and the record keeps its old sequence. | `appliedOnce` |

`level-re-read-keeps-the-sequence` is the code on `main`, not a planted fault.
Its counterexample: a person moves `P` to backlog and back to todo; the reconcile reads `P` as todo at sequence 3, finds it level and writes nothing; the backlog event, delivered late or replayed from its give-up, is above the record's sequence 1, applies, and stops the issue while Dispatch shows todo.
The model's rule, which the checks pass, moves a level record's sequence up to the row's, and takes the row's title, rank and priority with it.
The fix, with this counterexample replayed as Go tests against the real reconcile, the real give-up replay and a Dispatch stand-in, is in the pull request this one's body names.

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
- The reconcile reads Dispatch's row and applies it, or holds it, in one step: a row it reads is applied before any event that comes after the read. The Go reads the rows and then applies them in a transaction of its own; the transaction's own check (`issue_reconcile.go:338-350`) is the model's single step.
- A held row is released once the consumer has delivered and acknowledged every message up to the stream's last at the hold's time, which the Go reads as the consumer's position against its target (`DispatchTarget`, `ReconcilePosition`).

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
33.0 s of wall time against the five-minute limit, every check passing.
TLC decides both holds over 89,944 states in 19.9 s, simulation reaches both witnesses in 14.3 s,
and each of the four faults is caught in simulation within 3.5 s.
