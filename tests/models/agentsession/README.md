# Agent session model

[`agentsession.qnt`](agentsession.qnt) models one session of the Legion agent harness: its ordered log of events in Postgres, the lease row, the gateway that commits inputs, two drivers that take the lease in turn, one executor with its records, the tool processes, and the clients.
The Go code it describes is under `packages/daemon/internal/agentsession/` and `packages/daemon/internal/core/agentsession/`.

## What each part stands for

| Model | Harness |
| --- | --- |
| `log` | The session's events, in seq order. Each action that appends commits in one transaction. |
| `lease` | The session row's `lease_epoch` and whether `lease_expires_at > clock_timestamp()`. |
| `fenceOk` | The fenced `Write` predicate: the writer's epoch is the row's, and the lease has not expired. |
| `clientSend`, `gwCommit`, `gwAck` | A client sends a delivery; the gateway's `AppendInput`, idempotent by delivery id; the acknowledgement. `u1` is sent twice. |
| `gwCancel` | `session/cancel` from a client that sees a turn running: `cancel_requested {}`. |
| `acquire`, `resendReconcile` | `Acquire`, then `Load`. A driver that finds started calls with no result sends `Reconcile` and writes nothing until the answer; it sends `Reconcile` again when a restarted executor dropped the first. |
| `markMayHaveRun` | `Recovered` into the core: a `may_have_run` result for each call the executor reported missing. |
| `startTurn`, `replyWith`, `applyCancel`, `compact` | The driver's fenced writes: `turn_started`; a `model_reply` with its `tool_planned` events (and `turn_ended` for a final reply) in one `Write`; `cancel_applied` with `turn_ended`; one `checkpoint`. |
| `sendRun`, `sendKill` | `RunTool` and `KillTool`: commands to the executor, which may arrive in any order. |
| `pause`, `driverFenced`, `driverCrash`, `expireOrphan` | A holder stops renewing and its lease runs out while it still acts; a refused write tells it; a driver crashes; a crashed holder's lease runs out. |
| `exRun`, `exStart` | A `Run`'s two steps. First a starting record, `toolwrap` holding the tool at its gate, and the fenced `tool_started` write; then the go line, which releases the tool and makes the record running. The executor handles one command at a time per session, so nothing else of the session runs between them. A tool starts when it is released: from then on it runs whatever happens to the executor. A `Run` of a call that already has a record is refused. |
| `ex.newest` | The newest epoch the executor has seen for the session, kept in a file of the session's. Each command older than it (`Run`, `Kill`, `Reconcile`) is refused; a newer one becomes the newest. A driver whose `Reconcile` is refused has lost its lease. |
| `exReconcile`, `exKill`, `procExit`, `exCollect`, `exForget` | `Reconcile` from the records; `Kill`: a running call's group is stopped and recorded cancelled, and a starting call's `toolwrap` is killed, which keeps the gate shut, and recorded not started; a process exit; `AppendResult` from an exited record (ok, cancelled or not started); the record's deletion once the log holds the call's result. The model's `not_started` result is, in the executor, a `tool_result` with status `error` and the text "the tool did not run: its executor ended before it released the tool" (`ending` in `executor/watch.go`); the model's `cancelled` is status `cancelled`. |
| `exCrash`, `exRunCrash`, `machineLost` | The executor restarts and loses its memory; the records, `toolwrap` and the epoch file stay. A crash inside a `Run` after the fenced write comes after the go line (the tool runs, record running) or before it (`toolwrap` holds the tool at its gate, record starting); `exRunCrash` is a crash after the spawn and before the fenced write. At the restart the executor scans its records: it follows each starting record whose `toolwrap` lives, and drops each one whose `toolwrap` died while it was down (the crash's `dropped` set), which then counts as no record. The machine dies with its processes, records and epoch file. |
| `toolwrapGateClosed`, `toolwrapDie` | A followed `toolwrap` that holds its tool at the gate reads the end of its input and records the call not started, or dies and the follower's `markLost` records the call not started. Both give not started: the record never said running, so the tool never ran. |

The bounds are 2 drivers, 2 deliveries, 2 tool calls, 1 checkpoint, 1 cancel, 2 lease epochs (`MAX_EPOCH`) and 2 crashes of any part in one run (`MAX_CRASHES`).
A crash can happen at every step, and a lease can run out at every step of its holder.
`step` lists `progress` seven times beside `fault`, and `fault` lists `exCrash` twice and holds `toolwrapGateClosed` and `toolwrapDie`. A disjunct listed twice is the same disjunct, so TLC explores the same behaviours; the copies only weight sampled runs, so that a run takes a fault on about one step in eight, an executor crash lands inside a `Run`'s release window, and an orphan `toolwrap` stays starting long enough for a new driver to reconcile it.

## Properties

| Property | Holds when |
| --- | --- |
| `NoLostInput` | An acknowledged input is in the log exactly once, and no delivery is in it twice. |
| `NoSecondStart` | Each call's tool starts at most once, and never after the log holds the call's outcome: a may-have-run result is the call's one possible run. |
| `OneResultPerCall` | The log holds at most one `tool_result` per call. |
| `FencedWrites` | Every driver write committed while the lease row held the writer's epoch, unexpired. |
| `CheckpointKeepsPairs` | No checkpoint covers the model reply that made a call without also covering the call's result. |
| `MayHaveRunOnlyWithoutRecord` | A call is marked may-have-run only while the executor holds no record of its process. |
| `NotStartedOnlyWithoutStart` | An executor result says not started only for a call whose tool was never released. |
| `NoStartAfterNewerReconcile` | No process starts after a newer epoch reconciled its call or wrote in the session. |
| `NoStartAfterCancel` | No process starts whose `tool_started` committed after its turn's `cancel_applied`. A call whose `tool_started` came first was running at the cancel, and its `Kill` waits behind its `Run`. |

Each witness shows that the runs reach a state a property must survive: `duplicateAcknowledged`, `staleDriverActive`, `attachedAfterReconcile`, `attachedWhileStarting`, `mayHaveRunMarked`, `checkpointCoversCall`, `cancelKilledRunning` and `notStartedReported`.
The `run` definitions at the end of the file are fixed traces of the same paths.
`runAfterResultRefusedTest` is the 15-step trace PlanA13 found at `77f53b1`. A `Run` dies before its fenced write and leaves its call a `not_started` result; the executor deletes the record; a newer epoch's queued `Run` of the call then reached the executor and started the tool, breaking `NoSecondStart` and `NotStartedOnlyWithoutStart`. The fenced write now refuses a call whose `tool_started` or result the log holds, as the session log does (`ErrStarted`, `ErrResultExists`), and the scripted run holds both properties to its end.

Random simulation did not find this trace, before or after the fix's fault was planted. On the model with `start-without-log-refusals` applied, no run broke `NoSecondStart` in 10,000 samples of 40 steps on seeds 0x51a7, 0x1 and 0x2, in 10,000 samples of 60 and of 80 steps, or in 50,000 samples of 40 steps (seed 0x51a7); nor `NotStartedOnlyWithoutStart` in 10,000 samples of 40 steps. Two other weightings (`exRunCrash` listed three times; also `toolwrapGateClosed` and `toolwrapDie` among the executor's steps) missed it on all three seeds, and the second stopped reaching `attachedWhileStarting`. A probe counted how far 10,000 runs got along the path: a `Run` crashed before its fenced write in 102, a newer epoch held the lease with that call unstarted in 51, a newer epoch's `Run` of the call was queued in 5, the call then had its result in 1, and the record was also gone in 0. A sampled run is no evidence for a path this narrow; an inductive check over every state is.

## Fault patches

| Patch | Change | Refutes |
| --- | --- | --- |
| `start-without-fenced-write` | The executor writes `tool_started` without the lease fence. | `NoStartAfterNewerReconcile` |
| `start-despite-refused-write` | The executor releases the tool although its fenced `tool_started` write was refused. | `NoSecondStart`, in `staleRunStartsNothingTest` (a test-stage fault) |
| `start-without-log-refusals` | The fenced `tool_started` write no longer refuses a call whose `tool_started` or result the log holds. | `NoSecondStart`, in `runAfterResultRefusedTest` (a test-stage fault) |
| `reconcile-during-run` | The executor answers a newer epoch's `Reconcile` between a `Run`'s fenced write and the tool's release. | `NoStartAfterNewerReconcile` |
| `ack-before-commit` | The gateway acknowledges an input before it commits it. | `NoLostInput` |
| `reply-unfenced` | A driver saves a model reply without the lease fence. | `FencedWrites` |
| `start-after-cancel` | The fenced `tool_started` write no longer refuses a call of a cancelled turn. | `NoStartAfterCancel` |
| `checkpoint-splits-pair` | A compaction covers the whole log. | `CheckpointKeepsPairs` |
| `mark-may-have-run-with-record` | A new driver marks every started call may-have-run without asking the executor. | `MayHaveRunOnlyWithoutRecord` |
| `reconcile-starting-as-missing` | `Reconcile` reports a call missing while its record says starting and its `toolwrap` lives. | `MayHaveRunOnlyWithoutRecord` |
| `kill-running-as-not-started` | `Kill` records a call whose tool was released as not started. | `NotStartedOnlyWithoutStart` |
| `mark-may-have-run-after-result` | A driver marks may-have-run every call its `Reconcile` answered missing, also one whose result is in the log and whose record the executor deleted. | `OneResultPerCall` |

The two faults on `NoSecondStart` are test-stage faults (`tests` in `tests/models/manifest.json`): the runner applies each patch and reruns the named scripted run, which must fail. Random simulation misses both (above, and below), and `validate` refuses a fault bound to the `exhaustive` stage while `depths.ci` has no exhaustive bounds.

`start-despite-refused-write` is the `c-model` check's two-runs control ("Let the executor start a tool without checking the token: Quint must report a trace with two runs of one call"). On the patched model this trace runs one call twice: acquire d1, `clientSend` u1, `gwCommit` u1, `startTurn` d1, `replyWith(d1, {c1})`, `sendRun(d1, c1)`, `pause` d1, acquire d2, d1's `exRun` of c1 at epoch 1 (its write refused, the tool released), `exStart`, `machineLost`, `sendRun(d2, c1)`, d2's `exRun` at epoch 2, `exStart`: two starts of c1, and `NoSecondStart` false. A committed scripted run cannot reach the second start, because on the correct model the refused `Run` starts nothing; the check CI runs is `staleRunStartsNothingTest` failing on the patched model. Random simulation missed it (10,000 samples of 40 steps at seed 0x51a7): the record `ErrHasRecord` checks holds d2's `Run` back until a machine loss takes it. The patch that once ran as `start-without-fenced-write-runs-twice` refuted `NoSecondStart` only through the missing log refusals; with them in the model it no longer does, so that entry is gone.

## Rules the implementation must keep

The properties hold for this protocol, so the Go code must keep each rule the model takes as given:

- The fenced `tool_started` write fails when the lease moved, when the call's turn has `cancel_applied`, and when the log already holds the call's `tool_started` or result (the session log's `ErrStarted` and `ErrResultExists`).
- The executor writes the starting record and holds the tool at `toolwrap`'s gate before the fenced write, and releases it only after the write commits.
- The executor handles one command at a time per session; a `Run` holds the session from its fenced write until the tool is released.
- The executor refuses a command whose epoch is older than the newest it has seen for the session, and a `Run` of a call it already has a record of.
- `Reconcile` reports a call whose record says starting and whose `toolwrap` lives as live, and reports it missing only once that `toolwrap` is gone.
- `Kill` of a starting call kills its `toolwrap` and records the call not started, so its result reaches the log; a call whose tool was released is recorded cancelled. Not started is reported only for a tool that was never released.
- The executor deletes a call's record once the log holds the call's result. A later `Reconcile` of that call answers missing, so a driver reconciles, and marks may-have-run, only calls whose result the log does not hold.
- A driver sends `Run` for a call at most once in its lease epoch, and never once the log holds the call's `tool_started`. A retried `Run` whose first try reached `toolwrap` starts the tool twice.
- A driver that acquires a session with started calls and no result writes nothing until `Reconcile` answers, and sends `Reconcile` again when a restarted executor dropped it.
- `AppendResult` commits nothing for a call that already has a `tool_result`, a `may_have_run` one included.
- A compaction covers to an exchange boundary: no call whose reply is before it has its result after it.

## What the model leaves out

- Postgres does not fail, and `NOTIFY` is not modelled: a driver reads the log as it stands. In one epoch a driver's own `Run` is the only source of a `tool_started`, and `Load` after `Acquire` reads every one committed before, so a later view changes none of its decisions.
- `acquire` reads the whole log, where the contract's `Load` reads the newest checkpoint and the events after it. The checkpoint takes no part in recovery here, so the model cannot see a resume that loses an input or a call the checkpoint covers; `CheckpointKeepsPairs` is what keeps a covered call's result inside the covered part.
- Time: a lease runs out by `pause` or `expireOrphan`; renewal and the 20-second stop are not modelled.
- The executor's process start time check against a reused pid, and the 30-second bound on `toolwrap`'s answer.
- The executor's `markLost`: a running record whose `toolwrap` and tool are both gone becomes exited with its end unknown, and its result has status `error`. The model has no action for it; such a call is still recorded exited, so no property depends on it.
- A release failure inside a live `Run`: `toolwrap` ends before the go line, the executor removes the record, and the call is then missing, so the next driver marks it may-have-run. The model has no action for it; marking a call that never ran as may-have-run is conservative, so no property depends on it.
- A `Reconcile` that reaches a starting record after its `toolwrap` died and before the follower's `markLost` drops the record and reports the call missing, so the driver marks it may-have-run. The model has no action for that race, in which the follower loses; marking a call that never ran as may-have-run is conservative, so no property depends on it.
- A crash of the executor drops the commands it had not handled, a `Kill` included, and the driver does not send it again; a call that was running at the cancel can then run to its end and log `ok`.
- Deadlines, provider errors and fallbacks, documents, subagents and the child-end outbox, Envoy, and ACP streaming.
- A compaction covers to the newest boundary that splits no pair; the core may choose an older one.

## Run it

Install the pinned tools as [Tools](../README.md#tools) says, then, from the repository root:

```sh
go -C tools run ./models/cmd/models run agentsession --depth ci
```

The exhaustive stage runs TLC only in a build Job, as [Build Jobs](../README.md#build-jobs) says:

```sh
go -C tools run ./models/cmd/models job agentsession --depth deep --stage exhaustive \
  --image 'docker.io/library/debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e'
```
