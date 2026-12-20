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
| `exRun`, `exStart` | A `Run`'s two steps: the fenced `tool_started` write, then the spawn of `toolwrap`, after which the record says running. The executor handles one command at a time per session, so nothing else of the session runs between them. A tool process starts when its `toolwrap` is spawned: from then on it runs whatever happens to the executor. |
| `exReconcile`, `exKill`, `procExit`, `exCollect` | `Reconcile` from the records; `Kill` of a process group, `toolwrap`'s while its record says starting; a process exit; `AppendResult` from an exited record. |
| `exCrash`, `machineLost` | The executor restarts and loses its memory (records and `toolwrap` stay). A `Run` it was in after its fenced write had either not spawned `toolwrap` (its starting record has no live `toolwrap`, which the model folds into no record) or had spawned it (record `starting`). The machine dies with its processes and records. |
| `toolwrapStart`, `toolwrapDie` | A `toolwrap` that outlived its executor fills its starting record, or dies before it does. |

The bounds are 2 drivers, 2 deliveries, 2 tool calls, 1 checkpoint, 1 cancel, 2 lease epochs (`MAX_EPOCH`) and 2 crashes of any part in one run (`MAX_CRASHES`).
A crash can happen at every step, and a lease can run out at every step of its holder.
`step` lists `progress` seven times beside `fault`, and `fault` lists `exCrash` twice and holds `toolwrapStart` and `toolwrapDie`. A disjunct listed twice is the same disjunct, so TLC explores the same behaviours; the copies only weight sampled runs, so that a run takes a fault on about one step in eight, an executor crash lands inside a `Run`'s spawn window, and an orphan `toolwrap` stays starting long enough for a new driver to reconcile it.

## Properties

| Property | Holds when |
| --- | --- |
| `NoLostInput` | An acknowledged input is in the log exactly once, and no delivery is in it twice. |
| `NoSecondStart` | Each call's process starts at most once, and never after the log holds the call's outcome: a may-have-run result is the call's one possible run. |
| `FencedWrites` | Every driver write committed while the lease row held the writer's epoch, unexpired. |
| `CheckpointKeepsPairs` | No checkpoint covers the model reply that made a call without also covering the call's result. |
| `MayHaveRunOnlyWithoutRecord` | A call is marked may-have-run only while the executor holds no record of its process. |
| `NoStartAfterNewerReconcile` | No process starts after a newer epoch reconciled its call or wrote in the session. |
| `NoStartAfterCancel` | No process starts whose `tool_started` committed after its turn's `cancel_applied`. A call whose `tool_started` came first was running at the cancel, and its `Kill` waits behind its `Run`. |

Each witness shows that the runs reach a state a property must survive: `duplicateAcknowledged`, `staleDriverActive`, `attachedAfterReconcile`, `attachedWhileStarting`, `mayHaveRunMarked`, `checkpointCoversCall` and `cancelKilledRunning`.
The `run` definitions at the end of the file are fixed traces of the same paths.

## Fault patches

| Patch | Change | Refutes |
| --- | --- | --- |
| `start-without-fenced-write` | The executor writes `tool_started` without the lease fence. | `NoStartAfterNewerReconcile`, and as `start-without-fenced-write-runs-twice`, `NoSecondStart` (one call run under each epoch's `Run`) |
| `reconcile-during-run` | The executor answers a `Reconcile` between a `Run`'s write and its start. | `NoSecondStart` |
| `ack-before-commit` | The gateway acknowledges an input before it commits it. | `NoLostInput` |
| `reply-unfenced` | A driver saves a model reply without the lease fence. | `FencedWrites` |
| `start-after-cancel` | The fenced `tool_started` write no longer refuses a call of a cancelled turn. | `NoStartAfterCancel` |
| `checkpoint-splits-pair` | A compaction covers the whole log. | `CheckpointKeepsPairs` |
| `mark-may-have-run-with-record` | A new driver marks every started call may-have-run without asking the executor. | `MayHaveRunOnlyWithoutRecord` |
| `reconcile-starting-as-missing` | `Reconcile` reports a call missing while its record says starting and its `toolwrap` lives. | `MayHaveRunOnlyWithoutRecord` |

## Rules the implementation must keep

The properties hold for this protocol, so the Go code must keep each rule the model takes as given:

- The fenced `tool_started` write fails when the lease moved, and also when the call's turn has `cancel_applied`.
- The executor handles one command at a time per session; a `Run` holds the session from its fenced write until its record says running.
- `Reconcile` reports a call whose record says starting and whose `toolwrap` lives as live, and reports it missing only once that `toolwrap` is gone.
- A driver sends `Run` for a call at most once in its lease epoch, and never once the log holds the call's `tool_started`. A retried `Run` whose first try reached `toolwrap` starts the tool twice.
- A driver that acquires a session with started calls and no result writes nothing until `Reconcile` answers, and sends `Reconcile` again when a restarted executor dropped it.
- `AppendResult` commits nothing for a call that already has a `tool_result`, a `may_have_run` one included.
- A compaction covers to an exchange boundary: no call whose reply is before it has its result after it.

## What the model leaves out

- Postgres does not fail, and `NOTIFY` is not modelled: a driver reads the log as it stands. In one epoch a driver's own `Run` is the only source of a `tool_started`, and `Load` after `Acquire` reads every one committed before, so a later view changes none of its decisions.
- `acquire` reads the whole log, where the contract's `Load` reads the newest checkpoint and the events after it. The checkpoint takes no part in recovery here, so the model cannot see a resume that loses an input or a call the checkpoint covers; `CheckpointKeepsPairs` is what keeps a covered call's result inside the covered part.
- Time: a lease runs out by `pause` or `expireOrphan`; renewal and the 20-second stop are not modelled.
- The process start time check against a reused pid.
- `Kill`'s epoch check: every `Kill` follows a committed `cancel_applied`, so refusing a stale one changes no property here.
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
