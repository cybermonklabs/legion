# Agent session model

This model covers one session of the Legion agent harness: its ordered log of events in Postgres, the lease row, the gateway that commits inputs, two drivers that take the lease in turn, one executor with its records, the tool processes, and the clients.
The Go code it describes is under `packages/daemon/internal/agentsession/` and `packages/daemon/internal/core/agentsession/`.

## Files and modules

[`protocol.qnt`](protocol.qnt), module `protocol`, is the protocol with its bounds as constants (`DRIVERS`, `CALLS`, `DELIVERIES`, `MAX_SENDS`, `MAX_EPOCH`, `MAX_CRASHES`).
It reads the log only as a summary: one variable per fact a reader of the log reads (the table below).
No definition names a driver, call or delivery, and `assume SendsCoverDeliveries` is the one assumption about the constants.
It holds the actions, the properties and `Holds`, their conjunction, the witnesses, the inductive invariant's clauses (`Inv`), and the steps.

[`agentsession.qnt`](agentsession.qnt) holds six modules:

| Module | What reads it |
| --- | --- |
| `bounds` | Every other module: 2 drivers, 2 calls (`CALL_ORDER` c1, c2), 2 deliveries (`u1` sent twice, `u2` once), `MAX_EPOCH` 2 and `MAX_CRASHES` 2. |
| `agentsession` | The manifest's `quint.module`: the scripted runs, `Agrees`, and the extension schedules for Go replay. It keeps the session's log (`log`) and each process start and Model Context Protocol (MCP) send (`startList`) as history no guard reads. |
| `agentsessionSim` | Sampled runs: `init` and `protocol`'s `stepWeighted`, the holds and the witnesses. |
| `agentsessionTlc` | TLC: `protocol`'s `stepOnce`, the holds, the witnesses and `ViewSym`, which counts a state and its swap of `d1` and `d2` as one. |
| `agentsessionInd` | The inductive check: `stepOnce`, the holds, `TypeOK`, `Bounds` and `IndInv`. |
| `agentsessionCoreReplay` | Sampled Go replay of plain executor calls. The scripted extension schedules instead drive the real driver. |

Each instance module imports `protocol` as `P` and declares again each property and witness it checks (`val NoLostInput = P::NoLostInput`): the manifest validator reads the main module's own text, and a TLA+ transpile drops an imported module's definitions that the main module does not use.
A trace names `protocol`'s variables `agentsession::P::<name>`, and the main module's own variables by their names.

Each action of `agentsession` runs `protocol`'s action of its name and appends what that action commits to the log.
Its reads of the log, the log model, keep their names with an `o` prefix (`oTurns`, `oBoundary`, `oStartOf`): the protocol as it reads the log itself, which the summary stands for.
So the scripted runs and the replay name the log's actions and see the log.
A trace records the first action a step enters after its most recent `any`.
`reply` and `exCrash` make their own picks because the append needs them.
At least half the reply choices plan only ordinary executor calls, so rare executor recovery paths get more samples. A separate branch still allows every combination of hooks and tool placements.
`fault` keeps its run-crash branch unnamed, drawing from `P::runCrashPicks(cmd)`: a named `runCrash` has no `any` inside, so traces would record `runCrash`, which the replay does not know.
The server branch appears in sampled traces as `mcpServerStep`. It applies a driver-side send or records a lost response for an executor-side call, according to placement.
The wrapper's `step` takes `stepWeighted`'s branches with its weights.

## What each part stands for

| Model | Harness |
| --- | --- |
| The log | The session's events, in seq order. Each action that appends commits in one transaction. In `protocol` the log is the summary below. |
| `leaseEpoch`, `leaseLive` | The session row's `lease_epoch` and whether `lease_expires_at > clock_timestamp()`. |
| `fenceOk` | The fenced `Write` predicate: the writer's epoch is the row's, and the lease has not expired. |
| `clientSend`, `gwCommit`, `gwAck` | A client sends a delivery; the gateway's `AppendInput`, idempotent by delivery id; the acknowledgement. `u1` is sent twice. |
| `gwCancel` | `session/cancel` from a client that sees a turn running: `cancel_requested {}`. |
| `acquire`, `resendReconcile` | `Acquire`, then `Load`. A driver sends `Reconcile` for started executor calls with no result and waits for its answer before writing. It resends the command if a restarted executor dropped it. Driver-side calls need no executor command: a start from an earlier lease without a result goes straight to the missing set. |
| `markMayHaveRun` | Recovery writes a `may_have_run` result for each missing call that still has no result. A fenced start of a driver-side call is enough: the new driver cannot distinguish a crash before the send from a lost answer after the server applied the call. |
| `settleUnreachable` | The active driver, still holding the session lease, writes `may_have_run` for a started executor call without a result after its executor registration expires or it cannot confirm a queued stop after retry. It leaves the physical record and process alone. |
| `settleLostRun` | The active driver records `may_have_run` after a sent `Run` lost its answer and reconciliation reports no record. A command still in flight can arrive, but its late `tool_started` must be refused. |
| `startTurn`, `replyWith`, `applyCancel`, `compact` | The driver's fenced writes: `turn_started`; a `model_reply` with its `tool_planned` events (and `turn_ended` for a final reply) in one `Write`; `cancel_applied` and `turn_ended` together in the model; one `checkpoint`. |
| `sendRun`, `sendKill` | `RunTool` and `KillTool`: commands to the executor, which may arrive in any order. |
| `pause`, `driverFenced`, `driverCrash`, `expireOrphan` | A holder stops renewing and its lease runs out while it still acts; a refused write tells it; a driver crashes; a crashed holder's lease runs out. |
| `exRun`, `exStart` | A `Run`'s two steps. First a starting record, `toolwrap` holding the tool at its gate, and the fenced `tool_started` write; then the go line, which releases the tool and makes the record running. The executor handles one command at a time per session, so nothing else of the session runs between them. A tool starts when it is released: from then on it runs whatever happens to the executor. A `Run` of a call that already has a record is refused. |
| `newest` | The newest epoch the executor has seen for the session, kept in a file of the session's. Each command older than it (`Run`, `Kill`, `Reconcile`) is refused; a newer one becomes the newest. A driver whose `Reconcile` is refused has lost its lease. |
| `exReconcile`, `exKill`, `procExit`, `exCollect`, `exForget` | `Reconcile` from the records; `Kill`: a running call's group is stopped and recorded cancelled, and a starting call's `toolwrap` is killed, which keeps the gate shut, and recorded not started; a process exit; `AppendResult` from an exited record (ok, cancelled or not started); the record's deletion once the log holds the call's result. The model's `not_started` result is, in the executor, a `tool_result` with status `error` and the text "the tool did not run: its executor ended before it released the tool" (`ending` in `executor/watch.go`); the model's `cancelled` is status `cancelled`. |
| `exCrash`, `exRunCrash`, `machineLost` | The executor restarts and loses its memory; the records, `toolwrap` and the epoch file stay. A crash inside a `Run` after the fenced write comes after the go line (the tool runs, record running) or before it (`toolwrap` holds the tool at its gate, record starting); `exRunCrash` is a crash after the spawn and before the fenced write. At the restart the executor scans its records: it follows each starting record whose `toolwrap` lives, and drops each one whose `toolwrap` died while it was down (the crash's `dropped` set), which then counts as no record. The machine dies with its processes, records and epoch file. |
| `toolwrapGateClosed`, `toolwrapDie` | A followed `toolwrap` that holds its tool at the gate reads the end of its input and records the call not started, or dies and the follower's `markLost` records the call not started. Both give not started: the record never said running, so the tool never ran. |
| `runHook`, `writeHookFact` | A before-tool hook can allow, deny or fail. Its answer belongs to the lease that ran it. The driver commits an allow fact before it sends `Run` or writes a driver-side `tool_started`. On deny or failure it commits the fact and an `error` result in the same transaction. A committed fact survives lease loss. |
| `exMCPLostResponse` | An executor-side MCP request was issued, then cancelled or lost its response. The executor appends `tool_result{may_have_run}` unfenced and keeps its terminal record until `exForget`. After a restart drops an in-flight MCP record, driver recovery writes `may_have_run` instead. |
| `writeDriverStarted`, `sendMCP`, `applyMCP`, `writeMCPResult` | A driver writes the fenced `tool_started` first. Only the driver that wrote it may send the call, once. The server can apply the send even if its driver has stopped. The original driver writes a successful result only while it holds the lease; a new driver never sends the call again. |

The model treats an unreadable executor record as missing: the driver cannot establish the result from corrupted bytes, even when a file still exists.

The bounds are 2 drivers, 2 deliveries, 2 tool calls, 1 checkpoint, 1 cancel, 2 lease epochs (`MAX_EPOCH`) and 2 crashes of any part in one run (`MAX_CRASHES`).
A crash can happen at every step, and a lease can run out at every step of its holder.

## The summary state

Apalache's inductive check starts its step check from any state the invariant allows, so each variable needs a finite set to be drawn from; a list, or a record that holds a set, has none.
So `protocol` keeps one variable per field, and each read of the log is a read of the variable that stands for its fold:

| Variable | Meaning | In the log model |
| --- | --- | --- |
| `pending`, `toAck`, `acked`, `sends`, `cancelSent` | the gateway's requests, and the clients' acknowledgements, sends and cancel | `gw.*` |
| `leaseEpoch`, `leaseLive` | the lease row | `lease.*` |
| `drvEpoch`, `drvPhase`, `drvSent`, `drvKilled`, `drvMissing` | each driver's memory | `drivers.get(d).*` |
| `inbox`, `busyCall`, `busyEpoch`, `newest`, `records` | the executor | `ex.*` |
| `inputs` | `input` entries per delivery | `inputCount(u)` |
| `unseen` | an input committed after the newest `turn_started` and `model_reply` | `unseenInput` |
| `turns` | `turn_started` entries | `turns` |
| `turnOver` | the newest turn has its `turn_ended`; every earlier turn has one, since a turn starts only when none runs | `turnEnded(t)`, `running` |
| `cancelAsked` | a `cancel_requested` after the newest `turn_started` | `applyCancel`'s guard |
| `cancelledTurns` | turns with `cancel_applied` | `cancelled(t)` |
| `planTurn` | the turn of the call's `tool_planned`, 0 when unplanned | `planned(c)`, `turnOf(c)` |
| `replyNo` | which call-planning reply planned the call (1, 2, …), 0 when unplanned | the order part of `replyIdx(c)` |
| `plannedBefore`, `doneBefore` | the calls planned, and the calls with a result, when this call's reply committed | the rest of `replyIdx(c)`, for the boundary |
| `plans` | replies that planned a call | — |
| `startEpoch` | the epoch of the call's `tool_started`, 0 when none | `startedIn(c)`, `startedEpoch(c)` |
| `startCancelled` | calls whose `tool_started` committed after their turn's `cancel_applied` | `startOf(…).afterCancel` |
| `results`, `statuses` | `tool_result` entries per call, and their statuses | `finished(c)`, the count `OneResultPerCall` reads, the `may_have_run` and `not_started` reads |
| `unreachableSettled` | calls settled after registration expiry, an unconfirmed stop, or a lost Run followed by a missing-record answer | `unreachableCause` on trace entries only; not part of the stored `tool_result` |
| `maxEpoch` | the highest epoch of a driver write or a `tool_started` | `newerThan`'s fold |
| `unfenced` | some driver write committed while the fence failed | `FencedWrites`'s fold over `headEpoch` and `headLive` |
| `checkpointed`, `coveredReplies`, `coveredResults` | a checkpoint exists; the calls whose reply, and whose result, it covers | the checkpoint entry, `pairsKept(covers)` |
| `executor_may_have_run` in `statuses` | a `may_have_run` result written by the executor, distinguished from driver recovery | a `tool_result` with `author: executor` and `status: may_have_run` |
| `crashes`, `reconciledAt`, `dupSeen` | crashes so far; the newest epoch that reconciled each call; the deliveries committed again | `crashes`, `ghost.reconciledAt`, `ghost.dupSeen` |
| `starts`, `startedAfterOutcome`, `startedAfterNewer`, `startedAfterCancel` | tool starts per call, and whether some start had each flag | `ghost.starts` |
| `hooked`, `mcp` | calls with a before-tool hook or driver-side MCP placement | flags on `tool_planned` |
| `hookPending`, `hookFacts` | the lease and outcome of an uncommitted hook answer; the count, outcome and writer's epoch of committed facts | driver memory; `hook_ran` entries by call |
| `mcpSends`, `mcpApplied` | requests issued by the driver and requests applied by the server, counted separately | `startList` entries marked `mcp`; server state |
| `earlyUse`, `earlySend` | a tool started or sent before its required allow; an MCP send without `tool_started` at the sender's epoch | observations recorded at the process release or send in `startList` |

Each guard keeps the log model's conjuncts in its order, with only the reads replaced.
Every driver write runs `noteWrite(e)`, which raises `maxEpoch` and records whether the fence failed. `markMayHaveRun` runs it only for a nonempty set; `settleUnreachable` writes one result under the same fence.
`exRun`'s write keeps its refusals (stale, record, fence, cancelled turn, and the log's two: started and finished) as one predicate, `writes`, and sets `startEpoch`, `startCancelled` and `maxEpoch`.

**The boundary rule** (`coverNow`, which `compact` writes and `Agrees` checks in every state).
Over the log, a checkpoint covers to the largest `k` in `1..len` that splits no pair of a call's reply and its result.
That `k` is the log's length or the index of some call's reply: if `k < len` splits no pair and no reply is at `k`, then `k + 1` splits none either, since a pair that `k + 1` splits and `k` does not has its reply at `k`.
The reply of call `c` is such a `k` exactly when every call planned before it had its result before it: `plannedBefore.get(c).subseteq(doneBefore.get(c))`.
So when every planned call has its result the checkpoint covers the whole log; otherwise it covers up to the good reply with the largest `replyNo`, and `coveredReplies` and `coveredResults` are that call's `plannedBefore` and `doneBefore`.
`CheckpointKeepsPairs` is `coveredReplies.subseteq(coveredResults)`.

## The steps

```quint
action fault = any { gwCrash, driverFault, exCrash, runCrash, machineLost, toolwrapFault }
action faultWeighted = any { gwCrash, driverFault, exCrash, exCrash, runCrash, machineLost, toolwrapFault }
action stepOnce = any { progress, fault }
action stepWeighted = any { progress, progress, progress, progress, progress, progress, progress, faultWeighted }
```

`stepOnce` is the step Apalache and TLC read: each branch once.
`stepWeighted` is the step of sampled runs, with these weights: `progress` seven times, so a run takes a fault on about one step in eight and reaches the long recovery paths before both leases are spent; `exCrash` twice, and the toolwrap faults beside the crashes, so that an executor crash lands inside a `Run`'s release window and its orphan `toolwrap` stays starting long enough for a new driver to reconcile it.
A branch listed twice is the same branch, so the two steps have the same transitions.
[`steps-agree.sh`](steps-agree.sh) holds the four lists to that, and the `//tests/models:agentsession_steps` target runs it: it exits 1 naming a branch that one list has and another lacks, and 2 when a list is not one line of action names or is empty, so that a list it cannot read never passes.
Keep each list on one line.

## Turn liveness

[`liveness.qnt`](../agentsession-liveness/liveness.qnt) checks `TurnEventuallyEnds` with TLC: after a turn starts it eventually ends or the session is set aside with a nonempty reason. It imports this directory's `protocol.qnt` and takes its driver, executor, MCP server, fault and expiry steps unchanged, with two drivers, one tool call, one input and two lease epochs. The driver step includes the hook and MCP actions, so a reply may place the call behind a hook, on the driver's MCP client or on the executor's. A change to `protocol.qnt` that can leave a started turn open within those bounds makes `//tests/models:formal_model_agentsession_liveness` fail.

Client cancellation is possible but not fair: a client need never request one. A continuously enabled progress step cannot starve. Progress includes a process exiting, its executor being reported unreachable, and the MCP server step. The model also assumes that an orphan tool wrapper eventually observes its closed gate, a known bad session gets retried, and a healthy active turn does not lose its last available lease epoch. A recorded resume failure represents a permanently bad session; two further attempts set it aside. Operator release starts a separate recovery regime. This is not a claim about permanently unavailable Postgres or unbounded crashes.

Each tool has a per-call deadline. A nonresponsive executor's request also has a deadline; an expired registration or an unconfirmed stop lets the driver settle the uncertain result. A before-tool hook ends within its timeout, at most 30 seconds, and a timeout is a `fail` answer, which `runHook` includes. An MCP call ends within its server's call timeout, 300 seconds by default. The fair MCP server step stands for an answer or that deadline: without that step, a sent driver-side call could never get its result. A lost `Run` can leave a command in flight while reconciliation reports no record. The shared `settleLostRun` action and `lostRunResultRefusesLateStartTest` check that race; `NoStartAfterResult` is the part of `NoSecondStart` that rules out a late start after either a normal result or an uncertainty result.

Run `MODELS_JAVA=1 go -C tools run ./models/cmd/models run agentsession-liveness --depth ci --jobs 4 --enforce-limit`, or use `//tests/models:formal_model_agentsession_liveness`.

## Properties

| Property | Holds when |
| --- | --- |
| `NoLostInput` | An acknowledged input is in the log exactly once, and no delivery is in it twice. |
| `NoSecondStart` | Each call's tool starts at most once, and never after the log holds the call's outcome: a may-have-run result is the call's one possible run. |
| `OneResultPerCall` | The log holds at most one `tool_result` per call. |
| `FencedWrites` | Every driver write committed while the lease row held the writer's epoch, unexpired. |
| `CheckpointKeepsPairs` | No checkpoint covers the model reply that made a call without also covering the call's result. |
| `MayHaveRunOnlyWithoutRecord` (R2) | Normal driver recovery can mark a started call missing. A lost Run can also settle a planned call before any `tool_started`. Expired registration, an unconfirmed stop and lost Run settlement carry model evidence; they make no claim that a record stays absent. The property reads only driver results; `ExecutorMayHaveRunOnlyAfterStart` covers the executor's. |
| `NotStartedOnlyWithoutStart` | An executor result says not started only for a call whose tool was never released. |
| `NoStartAfterNewerReconcile` | No process starts after a newer epoch reconciled its call or wrote in the session. |
| `NoStartAfterCancel` | No process starts whose `tool_started` committed after its turn's `cancel_applied`. A call whose `tool_started` came first was running at the cancel, and its `Kill` waits behind its `Run`. |
| `NoStartWithoutAllow` | At each process release or send for a hooked call, that call's allow fact is already committed. |
| `DeniedNeverStarts` | A call whose hook denied or failed has no process release or MCP send. |
| `OneHookFact` | At most one before-tool fact is committed for a call and hook. |
| `NoMCPResend` | At most one MCP send occurs for a call, whether the driver or executor sends it, even after takeover. |
| `NoSendWithoutStarted` | At each driver-side MCP send, the call's `tool_started` at the sender's own epoch is already committed. |
| `ExecutorMayHaveRunOnlyAfterStart` | An executor writes `may_have_run` only for an executor-side MCP request issued after its fenced `tool_started` commits. |
| `EndsTurnAfterAllResults` | When the newest turn ends without cancellation, every call of that turn has a result. |

R2 does not say the tool failed or did not run. It says the driver could not establish its outcome. `NoSecondStart` and `OneResultPerCall` require the harness to leave the call settled even if its actual result becomes available later.

The inductive check does not cover `EndsTurnAfterAllResults`; the model checks it in sampled runs and the scripted trace below.

The witnesses cover acknowledgement, stale drivers, executor reconciliation, checkpoints, cancellation and driver recovery. `executorMayHaveRunWithRecord`, `executorMCPCancelInDoubt` and `executorMCPRestartInDoubt` distinguish a lost response with a retained record, cancellation after issue, and driver recovery after restart drops the record.

## The inductive invariant

`agentsessionInd`'s `IndInv` combines the core types, bounds and clauses with `ExtensionTypes` and `InvExtensions`.
Apalache checks three things: `IndInv` holds in the initial state; every step from any state where it holds leads to a state where it holds; and it implies each property registered for the inductive stage.
Those properties hold in every reachable state of the model at these bounds, at any depth.
`P::Inv` names no property, so the third check can fail: without its `InvSafety` group the first two pass and the third fails.

- `TypeOK` gives each variable a finite set, and `Bounds` keeps two of those ranges closed under a step: there are at most as many turns as committed deliveries, and at most as many call-planning replies as planned calls.
- `InvGateway`: an input to acknowledge is committed, and no delivery is sent more than its bound.
- `InvTurns`: no turn means no ended turn and no cancel; a cancelled turn has started; the newest turn, once cancelled, is over.
- `InvCalls`: calls that started, finished or have records were planned. A result has a status; a starting or not-started record means no process start, and a running, ok, cancelled or in-doubt one means one. A driver's `may_have_run` has a recorded start or explicit settlement evidence; an executor's in-doubt result has a recorded start. No `tool_started` follows `cancel_applied`.
- `InvDrivers`: a driver is idle exactly when it holds no epoch; two drivers never hold one epoch; what a driver sent or killed was planned; what a reconciled driver will mark has no record and started.
- `InvInbox`: one driver holds each epoch and sends a call's `Run` or `Kill` once in it; a `Run` of a started call is older than the `Run` that started it, so the executor refuses it as stale; a reconcile names started calls.
- `InvBusy`: a `Run` between its fenced write and the release holds a starting record of its own epoch, its call has no result and no start, nothing newer reached the session, and no newer driver has its `Reconcile` answer.
- `InvSafety`: the facts of the properties that no other clause implies, including that a present record beside a `may_have_run` result needs `unreachableSettled` evidence.
- `InvExtensions`: a prepared driver-side call and every queued executor `Run` are allowed by the hook. Driver-side calls never have executor records. An executor's in-doubt result belongs to an executor-side MCP call with one issue. The sending driver uses the epoch that wrote `tool_started`; its per-lease sent set still records the call if it holds that epoch. The server applies only requests already sent.

## What ties the replayed module to the proved step

The inductive check proves the properties of `protocol`'s `stepOnce` at this instance; it does not prove that `protocol` reads the log as the log model does, nor that `agentsession` takes the same transitions.
Three things tie them, all on scripted or sampled runs.

1. **`Agrees`**, in `agentsession`: summary variables are folds over the log; guard reads such as `unfinishedExecutor` and `unfinishedMCP` agree with the log; and properties and witnesses agree with their definitions over the log and `startList`.
   Every scripted run checks `Agrees`, as does the deep sample.
2. **The same seed.** The model this one replaced kept the log as its state, with the same step tree and pick domains, so with one seed the simulator made the same choices in both while their guards agreed, and the runs would part at the first guard or update that differed.
   A one-time comparison of every state of 8,200 runs of the two models (seeds `0x51a7`, `0x1`, `0x2` and `0x3` at 2,000 runs of 40 steps, and `TestSimulation`'s own `0x1234` at 200 runs of 60) found them equal.
3. **The guards' text**: the log model's conjuncts in its order, with only the reads replaced as the summary table says.

A path that no sampled run reaches is compared by none of these.
The 15-step defect below was such a path.

The witness runs of `agentsession` and of `agentsessionSim` at one seed must give the same trace statistics and the same count for each witness, which shows that `agentsession`'s `step` takes `stepWeighted`'s branches.
Run that pair again after any change to either step.

## Where each check runs

At the `ci` depth, independent targets typecheck and run the scripted tests and their faults, check initiation, preservation and implication, and sample holds, witnesses and search faults. Six witness shards divide a 12,000-sample budget; each shard also checks the holds, and a witness must be reached by its assigned shard. `attachedWhileStarting` is sampled only at `deep`; in CI, `heldToolwrapNeverStartsTest` requires it: driver 2 acquires the lease, then reconciles driver 1's still-starting call. The test checks that acquiring alone does not satisfy the witness and that reconciling does, in both the protocol and log models. Random sampling is not required to find this rare state in CI.
At the `deep` depth, `safety-and-controls` proves the inductive properties, samples `Agrees` and the other sampled hold, and checks the faults. `witnesses` samples all witnesses, `attachedWhileStarting` included, and lets the TLC model checker search for those sampling misses. The separate legs keep witness search off the job that checks planted faults.

Random runs stay because the inductive check cannot show that a state is reachable.
They show that the properties are not vacuous (the witnesses), that a planted fault breaks its property and not only the invariant, that the summary agrees with the log (`Agrees`), and they check the holds on a second engine.
They sample the model, not the Go code: `TestSimulation` in `packages/daemon/internal/agentsession/sim` runs the real log, driver and executor under fault schedules and replays the model's runs against them.

The Go replay archive keeps all 200 sampled traces at seed `0x1234`. Five fixed prefixes cover `exRunCrash`, `resendReconcile`, `toolwrapDie`, `toolwrapGateClosed` and a late `exRun` after `settleLostRun` under the live lease. [`quint-replay-sample.sh`](../../../packages/daemon/internal/agentsession/sim/quint-replay-sample.sh) chooses the shortest matching prefixes from pinned pools. Every test part checks the same action census; each trace is replayed by one part.

## Scripted runs and the defect random runs missed

The `run` definitions at the end of `agentsession` are fixed traces of the same paths.
`runAfterResultRefusedTest` is a 15-step trace found by reasoning toward the inductive invariant: a `Run` dies before its fenced write and leaves its call a `not_started` result; the executor deletes the record; a newer epoch's queued `Run` of the call then reached the executor and started the tool, breaking `NoSecondStart` and `NotStartedOnlyWithoutStart`.
The fenced write now refuses a call whose `tool_started` or result the log holds, as the session log does (`ErrStarted`, `ErrResultExists`), and the scripted run holds both properties to its end.

Random simulation did not find this trace, before or after the fix's fault was planted. On the log model with `start-without-log-refusals` applied, no run broke `NoSecondStart` in 10,000 samples of 40 steps on seeds 0x51a7, 0x1 and 0x2, in 10,000 samples of 60 and of 80 steps, or in 50,000 samples of 40 steps (seed 0x51a7); nor `NotStartedOnlyWithoutStart` in 10,000 samples of 40 steps. On this model, with the same patch, 10,000 runs of 40 steps found no violation either. Two other weightings (`exRunCrash` listed three times; also `toolwrapGateClosed` and `toolwrapDie` among the executor's steps) missed it on all three seeds, and the second stopped reaching `attachedWhileStarting`. A probe counted how far 10,000 runs got along the path: a `Run` crashed before its fenced write in 102, a newer epoch held the lease with that call unstarted in 51, a newer epoch's `Run` of the call was queued in 5, the call then had its result in 1, and the record was also gone in 0. A sampled run is no evidence for a path this narrow; the inductive check over every state is.

`mayHaveRunAfterRegistrationExpiryTest` first attaches a live record after driver takeover, with no `may_have_run`. It then expires the executor route while the record is still running. `mayHaveRunAfterFailedStopTest` loses confirmation of the queued stop and then acquires the session under a new lease without reconciling or starting the settled call again. In both runs the tool exits and its executor collects the local outcome and deletes the record; the log still has exactly one `may_have_run` result and the tool starts only once.

The Go trace replay injects these failures at the driver boundary and exercises the fenced result write and late executor collection against the real log. It does not simulate registry heartbeats or stop retries; the driver tests cover those paths.

`endsTurnTwoResults` starts two calls from one reply, marks the first as turn-ending, and collects both results.
It requires no turn end on the first result and exactly one `done` end, without a further model call, on the last result.
Sampled runs check `EndsTurnAfterAllResults` on the ordinary reply path; the scripted run covers the path where a tool ends the turn.
`failedEndingToolKeepsTurnOpenTest` checks that an ending tool returning `not_started` does not end the turn. Only an `ok` result from an ending tool can end it, and only after all calls finish.

## Fault patches

The patches in [`faults/`](faults/) change `protocol.qnt` or `agentsession.qnt`.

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
| `reconcile-starting-as-missing` | `Reconcile` reports a call missing while its record says starting and its `toolwrap` lives. | `MayHaveRunOnlyWithoutRecord`, in `heldToolwrapNeverStartsTest` (a test-stage fault) |
| `kill-running-as-not-started` | `Kill` records a call whose tool was released as not started. | `NotStartedOnlyWithoutStart` |
| `mark-may-have-run-after-result` | A driver marks may-have-run every call its `Reconcile` answered missing, also one whose result is in the log and whose record the executor deleted. | `OneResultPerCall` |
| `summary-drifts` | A model reply leaves the summary's `unseen` as it was. | `Agrees` |
| `start-before-allow` | The driver queues a process run without checking for the committed allow fact. | `NoStartWithoutAllow` |
| `hook-rerun-on-recovery` | A replacement driver reruns a hook with a committed allow fact and can append another fact without fencing it. | `OneHookFact`, in `hookNotRepeatedTest` (a test-stage fault); also `FencedWrites` if the replacement pauses before the write |
| `mcp-resend-on-recovery` | A replacement driver treats the previous driver's `tool_started` as its own permit to send. | `NoMCPResend` after a previous send, in `mcpNotResentTest` (a test-stage fault); `NoSendWithoutStarted` even without one |
| `executor-may-have-run-without-start` | The executor treats an unreleased call as a lost MCP response. | Search finds a violation of `ExecutorMayHaveRunOnlyAfterStart`; `executorRefusesInDoubtBeforeStartTest` checks the refusal on the unmodified model. |
| `end-after-first-result` | The driver ends the turn as soon as the turn-ending call returns. | `endsTurnTwoResults` before the last result |
| `extra-model-call` | The driver calls the model again after emitting `turn_ended`. | `endsTurnTwoResults` after the last result |

Each `//tests/models:control_agentsession_inductive_*` target applies one patch from [`proof-controls/`](proof-controls/) and runs that obligation with Apalache. It requires a counterexample to that obligation, including the second state for a failed preservation step. A timeout or missing verdict fails the target. Separately, `//tests/models:agentsession_proof_controls_apply` checks that each control and every registered fault still apply and that offset hunks stay in their named scopes.

Every fault on an inductive property must also break `IndInv`.
The runner applies each test-stage patch and reruns its named scripted run, which must fail.
`reconcile-starting-as-missing`, `hook-rerun-on-recovery` and `mcp-resend-on-recovery` are test-stage faults because a sampled search needs a takeover after a particular crash, and with the extension actions it found none of them within the 59-second limit of its part.
`summary-drifts` changes no property; only `Agrees` sees it after an input commits while a turn runs. `//tests/models:control_agentsession_summary_drifts` checks that the fixed-seed Quint run refutes only `Agrees` with the patch and completes without a violation on the clean model. The deeper sampling check remains separate.

`start-despite-refused-write` is the `c-model` check's two-runs control ("Let the executor start a tool without checking the token: Quint must report a trace with two runs of one call"). On the patched model this trace runs one call twice: acquire d1, `clientSend` u1, `gwCommit` u1, `startTurn` d1, `replyWith(d1, {c1})`, `sendRun(d1, c1)`, `pause` d1, acquire d2, d1's `exRun` of c1 at epoch 1 (its write refused, the tool released), `exStart`, `machineLost`, `sendRun(d2, c1)`, d2's `exRun` at epoch 2, `exStart`: two starts of c1, and `NoSecondStart` false. A committed scripted run cannot reach the second start, because on the correct model the refused `Run` starts nothing; the check CI runs is `staleRunStartsNothingTest` failing on the patched model. Random simulation missed it (10,000 samples of 40 steps at seed 0x51a7): the record check holds d2's `Run` back until a machine loss takes it.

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
- The before-tool allow fact commits before `Run` or a driver-side `tool_started` write. A denial or failure commits the fact and the error result in one transaction.
- Only the driver that wrote `tool_started` sends the driver-side MCP request, once.
- An executor sends an MCP request only after its fenced `tool_started` commits. A lost response or a cancellation after issue gives the executor's unfenced `may_have_run`; the executor keeps its record until the result commits and does not resend. If an executor restart drops the record, the recovering driver instead commits the fenced `may_have_run`.
- Before a driver can write decisions on recovery, it reconciles unfinished executor starts and reads unfinished driver starts from the log. It resends `Reconcile` if a restarted executor dropped it.
  For a driver-side MCP start without a result, it writes `may_have_run`; it must not send the call again.
  For a before-tool hook with a committed fact, it uses that fact rather than running the hook again.
- A fenced driver may settle a started executor call without an outcome after registration expiry or an unconfirmed stop, even if its record still exists.
- `AppendResult` commits nothing for a call that already has a `tool_result`, a `may_have_run` one included.
- A compaction covers to an exchange boundary: no call whose reply is before it has its result after it.

## What the model leaves out

- On cancellation, the model writes `cancel_applied` and `turn_ended` together. The core waits until no call is open before writing `turn_ended`; the extension replay checks that this follows the executor's terminal result.
- Postgres does not fail, and `NOTIFY` is not modelled: a driver reads the log as it stands. A driver's own actions in its epoch are the only source of new `tool_started` entries, and `Load` after `Acquire` reads every one committed before.
- `acquire` reads the whole log, where the contract's `Load` reads the newest checkpoint and the events after it. The checkpoint takes no part in recovery here, so the model cannot see a resume that loses an input or a call the checkpoint covers; `CheckpointKeepsPairs` is what keeps a covered call's result inside the covered part.
- Time: a session lease runs out by `pause` or `expireOrphan`. Executor-registration expiry and an unconfirmed stop are modeled as inputs to the settlement action; neither heartbeat intervals nor stop retry timing are modeled.
- The executor's process start time check against a reused pid, and the 30-second bound on `toolwrap`'s answer.
- The executor's `markLost`: a running record whose `toolwrap` and tool are both gone becomes exited with its end unknown, and its result has status `error`. The model has no action for it; such a call is still recorded exited, so no property depends on it.
- A release failure inside a live `Run`: `toolwrap` ends before the go line, the executor removes the record, and the call is then missing, so the next driver marks it may-have-run. The model has no action for it; marking a call that never ran as may-have-run is conservative, so no property depends on it.
- A `Reconcile` that reaches a starting record after its `toolwrap` died and before the follower's `markLost` drops the record and reports the call missing, so the driver marks it may-have-run. The model has no action for that race, in which the follower loses; marking a call that never ran as may-have-run is conservative, so no property depends on it.
- Before-tool hooks are modelled as at most one hook per call. Hook selection and placement are fixed at planning. `runHook` covers both a local hook and the driver's request to run an executor-placed hook; it leaves out the executor's separate epoch refusal. The step requires a live lease, unlike `sendRun`; a stale driver's fact write would be fenced out anyway. Other hook points, hook input and output bytes, and the order of multiple hooks are outside the model.
- An executor-side MCP call follows `Run`; the release step represents issuing the request. The runtime keeps its MCP record `starting` throughout the request and tracks the call in memory; the model uses `running` for that combination. The model does not track the executor-side server separately, driver-side cancellation and error results, SDK setup, the server's current-epoch authorization check, or a paused driver's send after replacement has already recorded `may_have_run`. In the safety checks an issued request may remain unapplied. Only `liveness.qnt` assumes that the server step eventually happens, as [Turn liveness](#turn-liveness) says.
- Deadlines, provider errors and fallbacks, documents, subagents and the child-end outbox, Envoy, and ACP streaming.
- A compaction covers to the newest boundary that splits no pair; the core may choose an older one.
- The proof covers this instance's bounds, not every number of drivers, calls, deliveries, epochs and crashes.

## Run each check

Install the pinned tools as [Tools](../README.md#tools) says (`tools --java` for Apalache), then, from the repository root:

```sh
MODELS_JAVA=1 go -C tools run ./models/cmd/models run agentsession --depth ci --enforce-limit
quint typecheck tests/models/agentsession/agentsession.qnt
quint test tests/models/agentsession/agentsession.qnt --main agentsession
bash tests/models/agentsession/steps-agree.sh tests/models/agentsession/protocol.qnt \
  tests/models/agentsession/agentsession.qnt tests/models/manifest.json
bash tests/models/agentsession/proof-controls-applies.sh
```

To replay the sampled steps against the Go harness, set `LEGION_TEST_PG_DSN` to an isolated PostgreSQL instance:

```sh
GOFLAGS=-p=2 go -C packages/daemon test ./internal/agentsession/sim -run '^TestSimulation$/^quint$' -count=1
```

The inductive check runs against an Apalache server of its own, on a port no other run uses:

```sh
JVM_ARGS='-Xmx3g -Xss16m' "$QUINT_HOME/apalache-dist-$APALACHE_VERSION/apalache/bin/apalache-mc" server --port=28822 &
quint verify tests/models/agentsession/agentsession.qnt --main agentsessionInd --server-endpoint localhost:28822 \
  --inductive-invariant IndInv --invariants NoLostInput OneResultPerCall NoSecondStart FencedWrites \
  CheckpointKeepsPairs MayHaveRunOnlyWithoutRecord NoStartAfterNewerReconcile NoStartAfterCancel \
  NotStartedOnlyWithoutStart NoStartWithoutAllow DeniedNeverStarts OneHookFact NoMCPResend \
  NoSendWithoutStarted ExecutorMayHaveRunOnlyAfterStart
```

The witness pair, and `Agrees` over sampled runs:

```sh
W='duplicateAcknowledged staleDriverActive attachedAfterReconcile mayHaveRunMarked checkpointCoversCall cancelKilledRunning attachedWhileStarting notStartedReported executorMayHaveRunWithRecord executorMCPCancelInDoubt executorMCPRestartInDoubt'
quint run tests/models/agentsession/agentsession.qnt --main agentsessionSim --max-samples 10000 --max-steps 40 --seed 0x51a7 --witnesses $W
quint run tests/models/agentsession/agentsession.qnt --main agentsession --max-samples 10000 --max-steps 40 --seed 0x51a7 --witnesses $W
quint run tests/models/agentsession/agentsession.qnt --main agentsession --max-samples 10000 --max-steps 40 --seed 0x51a7 --invariant Agrees
```

On a build worker, supply the [declared model tools](../README.md#tools) and run both deep legs:

```sh
MODELS_JAVA=1 go -C tools run ./models/cmd/models run agentsession --depth deep --leg safety-and-controls
MODELS_JAVA=1 go -C tools run ./models/cmd/models run agentsession --depth deep --leg witnesses
```
