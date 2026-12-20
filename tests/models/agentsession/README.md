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
| `acquire` | `Acquire`, then `Load`. A driver that finds started calls with no result sends `Reconcile` and writes nothing until the answer. |
| `markMayHaveRun` | `Recovered` into the core: a `may_have_run` result for each call the executor reported missing. |
| `startTurn`, `replyWith`, `applyCancel`, `compact` | The driver's fenced writes: `turn_started`; a `model_reply` with its `tool_planned` events (and `turn_ended` for a final reply) in one `Write`; `cancel_applied` with `turn_ended`; one `checkpoint`. |
| `sendRun`, `sendKill` | `RunTool` and `KillTool`: commands to the executor, which may arrive in any order. |
| `pause`, `driverFenced`, `driverCrash`, `expireOrphan` | A holder stops renewing and its lease runs out while it still acts; a refused write tells it; a driver crashes; a crashed holder's lease runs out. |
| `exRun`, `exStart` | A `Run`'s two steps: the fenced `tool_started` write, then the process start under `toolwrap`, whose record says running. The executor handles one command at a time per session, so nothing else of the session runs between them. |
| `exReconcile`, `exKill`, `procExit`, `exCollect` | `Reconcile` from the records; `Kill` of a running process group; a process exit; `AppendResult` from an exited record. |
| `exCrash`, `machineLost` | The executor restarts and loses its memory (records and `toolwrap` stay); the machine dies with its processes and records. |

The bounds are 2 drivers, 2 deliveries, 2 tool calls, 1 checkpoint, 1 cancel, 2 lease epochs (`MAX_EPOCH`) and 2 crashes of any part in one run (`MAX_CRASHES`).
A crash can happen at every step, and a lease can run out at every step of its holder.
`step` lists `progress` seven times beside `fault`: the same disjunction, so TLC explores the same behaviours, while a sampled run takes a fault on about one step in eight and reaches the recovery paths.

## Properties

| Property | Holds when |
| --- | --- |
| `NoLostInput` | An acknowledged input is in the log exactly once, and no delivery is in it twice. |
| `NoSecondStart` | Each call's process starts at most once, and never after the log holds the call's outcome: a may-have-run result is the call's one possible run. |
| `FencedWrites` | Every driver write committed while the lease row held the writer's epoch, unexpired. |
| `CheckpointKeepsPairs` | No checkpoint covers a planned call without its result. |
| `MayHaveRunOnlyWithoutRecord` | A call is marked may-have-run only while the executor holds no record of its process. |
| `NoStartAfterNewerReconcile` | No process starts after a newer epoch reconciled its call or wrote in the session. |
| `NoStartAfterCancel` | No process starts whose `tool_started` committed after its turn's `cancel_applied`. A call whose `tool_started` came first was running at the cancel, and its `Kill` waits behind its `Run`. |

Each witness shows that the runs reach a state a property must survive: `duplicateAcknowledged`, `staleDriverActive`, `attachedAfterReconcile`, `mayHaveRunMarked`, `checkpointCoversCall` and `cancelKilledRunning`.
The `run` definitions at the end of the file are fixed traces of the same paths.

## Fault patches

| Patch | Change | Refutes |
| --- | --- | --- |
| `start-without-fenced-write` | The executor writes `tool_started` without the lease fence. | `NoStartAfterNewerReconcile` |
| `reconcile-during-run` | The executor answers a `Reconcile` between a `Run`'s write and its start. | `NoSecondStart` |
| `ack-before-commit` | The gateway acknowledges an input before it commits it. | `NoLostInput` |
| `reply-unfenced` | A driver saves a model reply without the lease fence. | `FencedWrites` |
| `start-after-cancel` | The fenced `tool_started` write no longer refuses a call of a cancelled turn. | `NoStartAfterCancel` |
| `checkpoint-splits-pair` | A compaction covers the whole log. | `CheckpointKeepsPairs` |
| `mark-may-have-run-with-record` | A new driver marks every started call may-have-run without asking the executor. | `MayHaveRunOnlyWithoutRecord` |

## Rules the implementation must keep

The properties hold for this protocol, so the Go code must keep each rule the model takes as given:

- The fenced `tool_started` write fails when the lease moved, and also when the call's turn has `cancel_applied`.
- The executor handles one command at a time per session; a `Run` holds the session from its fenced write until its record says running.
- A driver that acquires a session with started calls and no result writes nothing until `Reconcile` answers.
- `AppendResult` commits nothing for a call that already has a `tool_result`, a `may_have_run` one included.
- A compaction covers to an exchange boundary: no planned call before it has its result after it.

## What the model leaves out

- Postgres does not fail, and `NOTIFY` is not modelled: a driver reads the log as it stands. In one epoch a driver's own `Run` is the only source of a `tool_started`, and `Load` after `Acquire` reads every one committed before, so a later view changes none of its decisions.
- Time: a lease runs out by `pause` or `expireOrphan`; renewal and the 20-second stop are not modelled.
- `Reconcile` answers missing for no record and for a `starting` record whose `toolwrap` is gone; the model has no `starting` record. It does not model the process start time check against a reused pid.
- `Kill`'s epoch check: every `Kill` follows a committed `cancel_applied`, so refusing a stale one changes no property here.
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
