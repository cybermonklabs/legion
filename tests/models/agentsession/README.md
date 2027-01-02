# Agent session model

This model covers one Legion agent session, its log and lease, gateway, drivers, executor incarnations, reapers and processes.
The Go code it describes is under `packages/daemon/internal/agentsession/` and `packages/daemon/internal/core/agentsession/`.

## Files and modules

[`protocol.qnt`](protocol.qnt) composes the finite [`protocol_state.qnt`](protocol_state.qnt) with the gateway, driver, executor, stop and reaper transition modules. It defines the properties, witnesses, inductive invariant and steps.
Each transition module imports `protocol_state` and exports it again, because Quint 0.35.0 needs that export. Without it, the copies of `protocol_state`'s definitions in a transition module stay hidden, and `protocol`'s own export of them is skipped as already added. Then a module that imports `protocol` as `P`, such as `agentsessionInd`, fails to flatten with `QNT404` on the first state variable it names, for example `P::drvEpoch`.

[`bounds.qnt`](bounds.qnt) holds module `bounds`, the instance the inductive, scripted, simulated and TLC checks read (the liveness model sets its own smaller bounds): 2 drivers, 2 calls (`CALL_ORDER` c1, c2), 2 deliveries (`u1` sent twice, `u2` once), `MAX_EPOCH` 2 and `MAX_CRASHES` 2.
[`agentsession_ind.qnt`](agentsession_ind.qnt) holds module `agentsessionInd`, the inductive check: `stepOnce`, the holds, `TypeOK`, `Bounds` and `IndInv`. It has its own file so that compiling it reads only the protocol and the bounds, not the scripted runs.
[`agentsession_sim.qnt`](agentsession_sim.qnt) holds module `agentsessionSim`, which samples the protocol with `stepWeighted` for witnesses, holds, and planted faults.
[`agentsession.qnt`](agentsession.qnt) holds the log model and the exhaustive model.

| Module | What reads it |
| --- | --- |
| `agentsession` | The manifest's `quint.module`: the scripted runs, `Agrees`, and `TestSimulation`'s replay (`packages/daemon/internal/agentsession/sim`). It keeps the session's log (`log`) and the tool starts (`startList`) as history no guard reads. |
| `agentsessionTlc` | TLC: `protocol`'s `stepOnce`, the holds, the witnesses and `ViewSym`, which counts a state and its swap of `d1` and `d2` as one. |

Each instance module imports `protocol` as `P` and declares again each property and witness it checks (`val NoLostInput = P::NoLostInput`): the manifest validator reads the main module's own text, and a TLA+ transpile drops an imported module's definitions that the main module does not use.
A trace names `protocol`'s variables `agentsession::P::<name>`, and the main module's own variables by their names.

Each action of `agentsession` runs `protocol`'s action of its name and appends what that action commits to the log.
Its reads of the log, the log model, keep their names with an `o` prefix (`oTurns`, `oBoundary`, `oStartOf`): the protocol as it reads the log itself, which the summary stands for.
So the scripted runs and the replay name the log's actions and see the log.
A trace records the first action a step enters after its most recent `any`, which constrains the wrappers three ways.
`reply` and `exCrash` make their own picks, from `P::replyPicks`, `P::RELEASED` and `P::crashPicks(released)`, because the append needs them.
`fault` keeps its run-crash branch unnamed, drawing from `P::runCrashPicks(cmd)`: a named `runCrash` has no `any` inside, so traces would record `runCrash`, which the replay does not know.
And `step` takes `stepWeighted`'s branches with its weights.

## What each part stands for

| Model | Harness |
| --- | --- |
| The log | The session's events, in seq order. Each action that appends commits in one transaction. In `protocol` the log is the summary below. |
| `leaseEpoch`, `leaseLive` | The session row's `lease_epoch` and whether `lease_expires_at > clock_timestamp()`. |
| `fenceOk` | The fenced `Write` predicate: the writer's epoch is the row's, and the lease has not expired. |
| `clientSend`, `gwCommit`, `gwAck` | A client sends a delivery; the gateway's `AppendInput`, idempotent by delivery id; the acknowledgement. `u1` is sent twice. |
| `gwCancel` | `session/cancel` from a client that sees a turn running: `cancel_requested {}`. |
| `acquire`, `resendReconcile` | `Acquire`, then `Load`. A driver that finds started calls with no result sends `Reconcile` and writes nothing until the answer; it sends `Reconcile` again when a restarted executor dropped the first. |
| `markMayHaveRun` | `Recovered` into the core: a `may_have_run` result for each call the executor reported missing. |
| `settleUnreachable` | The active driver, still holding the session lease, writes `may_have_run` for a started call without a result after its executor registration expires or it cannot confirm a queued stop after retry. It leaves the physical record and process alone. |
| `settleLostRun` | The active driver records `may_have_run` after a sent `Run` lost its answer and reconciliation reports no record. A command still in flight can arrive, but its late `tool_started` must be refused. |
| `startTurn`, `replyWith`, `applyCancel`, `compact` | The driver's fenced writes: `turn_started`; a `model_reply` with its `tool_planned` events (and `turn_ended` for a final reply) in one `Write`; `cancel_applied` with `turn_ended`; one `checkpoint`. |
| `sendRun`, `sendKill` | `RunTool` and `KillTool`: commands to the executor, which may arrive in any order. |
| `pause`, `driverFenced`, `driverCrash`, `expireOrphan` | A holder stops renewing and its lease runs out while it still acts; a refused write tells it; a driver crashes; a crashed holder's lease runs out. |
| `exRun`, `exStart` | A `Run`'s two steps. First a starting record, `toolwrap` holding the tool at its gate, and the fenced `tool_started` write; then the go line, which releases the tool and makes the record running. The executor handles one command at a time per session, so nothing else of the session runs between them. A tool starts when it is released: from then on it runs whatever happens to the executor. A `Run` of a call that already has a record is refused. |
| `newest` | The newest epoch the executor has seen for the session, kept in a file of the session's. Each command older than it (`Run`, `Kill`, `Reconcile`) is refused; a newer one becomes the newest. A driver whose `Reconcile` is refused has lost its lease. |
| `exReconcile`, `exKill`, `procExit`, `exCollect`, `exForget` | `Reconcile` from the records; `Kill`: a running call's group is stopped and recorded cancelled, and a starting call's `toolwrap` is killed, which keeps the gate shut, and recorded not started; a process exit; `AppendResult` from an exited record (ok, cancelled or not started); the record's deletion once the log holds the call's result. The model's `not_started` result is, in the executor, a `tool_result` with status `error` and the text "the tool did not run: its executor ended before it released the tool" (`ending` in `executor/watch.go`); the model's `cancelled` is status `cancelled`. |
| `exCrash`, `exRunCrash`, `machineLost` | The executor restarts and loses its memory; the records, `toolwrap` and the epoch file stay. A crash inside a `Run` after the fenced write comes after the go line (the tool runs, record running) or before it (`toolwrap` holds the tool at its gate, record starting); `exRunCrash` is a crash after the spawn and before the fenced write. At the restart the executor scans its records: it follows each starting record whose `toolwrap` lives, and drops each one whose `toolwrap` died while it was down (the crash's `dropped` set), which then counts as no record. The machine dies with its processes, records and epoch file. |
| `toolwrapGateClosed`, `toolwrapDie` | A followed `toolwrap` that holds its tool at the gate reads the end of its input and records the call not started, or dies and the follower's `markLost` records the call not started. Both give not started: the record never said running, so the tool never ran. |


## Launch tickets, retirement and the drain

Every fork-capable admission takes a durable ticket before anything forks, and a stop closes those
tickets before it believes an empty cgroup.

| Model | Harness |
| --- | --- |
| `reserveLaunch(c)` | `ReserveToolAttempt`: the accepted reservation commits `launch_reserved` with its own log sequence, binds the admission to the executor incarnation, generation and cgroup instance, and raises the reservation watermark (`lastReserve`). An empty `c` is the reaper or helper launch kind, which plans no call. |
| `dupReserveLaunch(t)` | The same `AttemptID` reserved again: the log returns the receipt it already holds. No watermark, and no second fork right. |
| `claimLaunch(t)` | The single-use consume. One designated launcher takes the fork right once; a second claim, a revoked ticket, a sealed admission and a fenced incarnation all refuse it. |
| `handoffLaunch(t)` | The launcher proves the child exists and hands it over, which closes the right and makes the child a tracked process. A call's fork carries its own start record, so only the reaper and helper kind takes this path. |
| `abortLaunch(t)` | The launcher proves no process was forked, which closes the right. A launcher that cannot prove it leaves the right open. |
| `cgroupRetired(i, k)` | Pending request `k` retires incarnation `i`'s instance. Retirement seals admission for that incarnation: no reservation and no claim passes it, and every reservation no launcher consumed is revoked. Each pending request retires under its own request and head (`retirements`). |
| `confirmDrained(i, k)` | `ConfirmDrained`, under the stop's own serialization and only once every matching fork right is closed. The log mints the challenge (`DrainID` and cutoff) bound to this session, pending request `k`, incarnation, instance and that request's retirement. |
| `cgroupKill(i, k)`, `cgroupObserveEmpty(i, k)` | The kill through the pinned handle and the populated-zero read, both of which need request `k`'s challenge first. An observation taken before its challenge cannot be relabelled later. |

Stop requests overlap, as `stoptree.go`'s `requestStop` lets them: `stopRequest` adds the next
request to `pendingStops` whether or not one is pending, keeps the first request's cut, and makes
the inputs waiting now stop inputs too. `completeStop(d, k)` completes one pending request, in
either order, and the last one clears the stop inputs. Each pending request has its own
challenges: `endProcesses` answers every pending request under its own `{inc, generation, request}`
identity with the one generation cutoff, and each request's retirement carries its own head, so
one request's answer can never stand for another's. An answer that arrives after an earlier one
settled the incarnation is accepted and settles nothing again. The runs
`overlappingStopsLaterAnswerFirstTest`, `overlappingStopsEarlierAnswerFirstTest` and
`overlappingStopsGroupChallengesTest` cover both answer orders, both completion orders, the
refused replay of an answer with another cutoff, and one launch and one settlement throughout.

An exact duplicate reservation returns the receipt the first one got. The model represents that
receipt by its binding and its watermark: `dupReserveLaunch` leaves `lastReserve`, `reservedLaunch`
and `claimedLaunch` as they are, so the duplicate adds no admission and no right.

A crash loses records, not children. `exCrash` and `exRunCrash` drop the start records their
`dropped` set names and leave the forked processes alive, because a crashed executor kills nothing.
Only `toolwrapGateClosed` and `toolwrapDie`, where the gate proves the tool never ran, and the kill
and the fence, end a process.

Every executor start is a new incarnation. `exCrash` and `exRunCrash` restart the executor over the
same record directory, so they advance `currentInc` and keep the records the directory still
holds; `machineLost` advances it and loses the directory as well. This follows the executor, which
registers each start with a fresh `Incarnation` and carries the record directory across a crash
restart. The old incarnation keeps its generations, its reaper (a child, which a crash does not
kill), its live children and its reports, so its obligations are discharged under its own number.
A reservation an `exRunCrash` committed belongs to the incarnation that wrote it.

`exRunCrash` is a new admission: it commits the reservation and consumes the right in one step.
A Stop closes admission, because the log refuses a new reservation and a consume once a Stop is
pending (P1006), so `exRunCrash` is enabled only while no Stop is pending. Work admitted before the Stop keeps its
crashes. `exRunCrash` taken before `stopRequest` reaches the same state as a reservation, the Stop
and then the crash, because the Stop revokes only unconsumed tickets and this one is consumed in
the step. `exCrashWith` crashes a busy Run during the Stop. A replayed reservation of an attempt
admitted before the Stop is `dupReserveLaunch`, which writes nothing and checks no Stop.
`runCrashDuringStopAdmitsNothingTest` ends on the refused step with the reaper alive and
`canSpawn` true. `consumedRightSurvivesStopTest` keeps a consumed right open through the Stop, and
`unconsumedReservationRevokedByStopTest` shows the Stop revoking an unconsumed one.

A Run opens the session's generation before the log decides the call's own reservation, as
`executor/admit.go`'s `openGeneration` does before `admitLaunch`. So a Run whose call the log
refuses (a result exists, the call started, its turn was cancelled) may already have opened the
generation: that is `exRunOpensOnly`, one reaper-kind `launch_reserved` under the Run's epoch and
nothing for the call. It happens only when no generation is open and the reaper-kind reservation
itself is allowed. The executor's own refusals (a stale epoch, an existing record) come first and
open nothing, and so do the reaper reservation's refusals (a lease that is not live, a pending
Stop, the spawn rules, the bound, `ErrStaleGeneration`). `runAdmits` is the call's decision and
`runOpensGeneration` the generation's; `exRun` takes every Run the second does not open.

The bound on admissions is one per call per incarnation: `reserveLaunch` requires
`lastReserve.get(currentInc) < CALLS.size()`, which keeps the watermark inside `TypeOK`'s range.

## Sequences and counts

The log's own sequence is `rowSeq`: the number of rows committed so far, so the sequence of a
transaction's last row is `rowSeq` after it. `Agrees` holds `rowSeq` to `log.length()` in every
state, which is what makes the number a real position rather than a tally, multirow transactions
included.

A reaper's cutoff is the log sequence of the last `tool_started` **of its own generation**, and 0
where that generation started none. `genStarts` records it in the same transition as the start,
against the generation's `{inc, generation, instance}` identity, so a later generation's start
cannot move an earlier generation's number and a call's current placement is never read for it.
`deliverReportOne` requires the report to **equal** that number: an inflated cutoff would cover
work the generation never did, and a stale one would leave work uncovered.

`lastStart` and `lastReserve` count starts and reservations. They are the aggregate's watermarks
and are never compared with a cutoff: `watermarkOf` and the settlement read them, and nothing
else does. The drain carries a third number again - each retirement's `cutoff` in `retirements` is
the log head where that request's retirement sealed admission, which `cgroupRetired` takes from
`rowSeq`.

The model treats an unreadable executor record as missing: the driver cannot establish the result from corrupted bytes, even when a file still exists.

A death is not evidence. A kill, through the group or through one running call, ends processes but
proves nothing, so the incarnation and the cgroup instance it happened in carry a mark
(`pendingDeath`) that only a later durable positive observation of that same instance clears: an
accepted group report for the instance, or an accepted reaper report whose generation ran in it.
A report about another generation's instance answers nothing, and a group kill is answerable only
by a group report: a reaper report carries an observation its generation made before the kill and
merely delivered after it. A gate that closes, or a wrapper that dies, proves only that the tool
never execed: a child that was forked still owes positive evidence that it exited, so it leaves a
mark like any other death. Only where no child was forked at all is there nothing to observe. The
discharge of an incarnation therefore needs every generation covered, every reservation closed,
no live process, and no unanswered death. Every reservation, not only the consumed ones: an open
reservation can still be consumed and handed off, and a settlement over it would cover a
generation that has not started.

A generation belongs to a reaper launch: `reserveLaunch("")` opens the next one and is refused
while the one before it still owes evidence and was not lost. That refusal is
`ErrStaleGeneration`, and it is a disabled action here, not a flag: `staleGenerationRefusedTest`
ends on the refused step and `coveredGenerationAdvancesTest` opens the next generation once the
report is in.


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
| `crashes`, `reconciledAt`, `dupSeen` | crashes so far; the newest epoch that reconciled each call; the deliveries committed again | `crashes`, `ghost.reconciledAt`, `ghost.dupSeen` |
| `starts`, `startedAfterOutcome`, `startedAfterNewer`, `startedAfterCancel` | tool starts per call, and whether some start had each flag | `ghost.starts` |
| `reservedLaunch`, `claimedLaunch`, `closedLaunch` | the admissions the log accepted, the fork rights one launcher consumed, and the rights closed by handoff, proven abort, revocation or fence | `launch_reserved` entries and their outcomes |
| `dupLaunch` | admissions reserved again, which took the receipt the log already held | the idempotent `ReserveToolAttempt` answer |
| `drainIssued` | the challenges `ConfirmDrained` minted, each bound to its incarnation, instance, request and cutoff | `ProcessesEnded.DrainID` |
| `badLaunch`, `badDrain` | a fork rule broken (admission after the seal, a second claim) or a drain rule broken (a challenge over an open right, an observation without one) | — |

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
action stepWeighted = any { progressWeighted, progressWeighted, progressWeighted, progressWeighted, progressWeighted, progressWeighted, progressWeighted, faultWeighted }
```

`stepOnce` is the step Apalache and TLC read: each branch once.
`stepWeighted` lists progress seven times and the weighted fault group once.
Each progress choice draws one of 16 slots. Stop, reaper, model and launch work share slot 0 before a Stop and eight slots while one is pending.
While a committed start still has a starting record, the driver gets extra chances to take over the lease and reconcile before the tool releases or its wrapper exits.
The full session group is always available through at least one slot.
The fault group lists `exCrash` twice so a crash can land inside a Run's release window and leave a still-starting toolwrap for a new driver to reconcile.
[`steps-agree.sh`](steps-agree.sh) checks that both steps offer the same progress and fault choices, with the same weights in the log model.
The log model's `fault` must list each entry of `faultWeighted` as often: the name of a log action that wraps it under the same name, or the protocol action's body where the log model inlines it. A wrapper is compared by its name, not its body; an inlined body that calls `P::` for a name the log model wraps differs.
The check reads only the log module that defines `fault`, and indentation, spacing and line breaks do not change a branch; a string that spans lines, an empty element or a mismatched bracket stops the check with exit 2.
Keep `fault`, `faultWeighted`, `stepOnce`, `stepWeighted`, `progress`, `sessionProgress` and `stopProgress` in `protocol.qnt`, and `step`, `sessionProgress` and `stopProgress` in the log model, each on one line.

## Turn liveness

[`liveness.qnt`](../agentsession-liveness/liveness.qnt) checks `TurnEventuallyEnds` with TLC: after a turn starts it eventually ends or the session is set aside with a nonempty reason. It imports this directory's `protocol.qnt` and takes its driver, executor, fault and expiry steps unchanged, with two drivers, one tool call, one input and two lease epochs. A change to `protocol.qnt` that can leave a started turn open within those bounds makes `//tests/models:formal_model_agentsession_liveness` fail.

Client cancellation is possible but not fair: a client need never request one. A continuously enabled progress step cannot starve. Progress includes a process exiting or its executor being reported unreachable. The model also assumes that an orphan tool wrapper eventually observes its closed gate, a known bad session gets retried, and a healthy active turn does not lose its last available lease epoch. A recorded resume failure represents a permanently bad session; two further attempts set it aside. Operator release starts a separate recovery regime. This is not a claim about permanently unavailable Postgres or unbounded crashes.

Each tool has a per-call deadline. A nonresponsive executor's request also has a deadline; an expired registration or an unconfirmed stop lets the driver settle the uncertain result. A lost `Run` can leave a command in flight while reconciliation reports no record. The shared `settleLostRun` action and `lostRunResultRefusesLateStartTest` check that race; `NoStartAfterResult` is the part of `NoSecondStart` that rules out a late start after either a normal result or an uncertainty result.

Run `MODELS_JAVA=1 go -C tools run ./models/cmd/models run agentsession-liveness --depth ci --jobs 4 --enforce-limit`, or use `//tests/models:formal_model_agentsession_liveness`.

## Properties

| Property | Holds when |
| --- | --- |
| `NoLostInput` | An acknowledged input is in the log exactly once, and no delivery is in it twice. |
| `NoSecondStart` | Each call's tool starts at most once, and never after the log holds the call's outcome: a may-have-run result is the call's one possible run. |
| `OneResultPerCall` | The log holds at most one `tool_result` per call. |
| `FencedWrites` | Every driver write committed while the lease row held the writer's epoch, unexpired. |
| `CheckpointKeepsPairs` | No checkpoint covers the model reply that made a call without also covering the call's result. |
| `MayHaveRunOnlyWithoutRecord` (R2) | Normal recovery can mark a started call missing. A lost Run can also settle a planned call before any `tool_started`. Expired registration, an unconfirmed stop and lost Run settlement carry model evidence; they make no claim that a record stays absent. |
| `NotStartedOnlyWithoutStart` | An executor result says not started only for a call whose tool was never released. |
| `NoStartAfterNewerReconcile` | No process starts after a newer epoch reconciled its call or wrote in the session. |
| `NoStartAfterCancel` | No process starts whose `tool_started` committed after its turn's `cancel_applied`. A call whose `tool_started` came first was running at the cancel, and its `Kill` waits behind its `Run`. |
| `NoTurnFromInputAfterStop` | No turn, and no model call, comes from an input the stop's cut already took. |
| `NoLiveProcessAtStopComplete` | No stop completes while a process of the session still lives. |
| `NoStartInRetiredInstance` | No tool starts in a cgroup instance retirement has closed. |
| `FenceClosesOpenCalls` | A fence closes every planned call of the fenced incarnation that has no result. |
| `ChargesOnce` | A stopped model attempt is charged at most once, and only for usage it sent. |
| `NoUnticketedFork` | Every live process came from a fork right that one launcher consumed, under a reservation the log holds. |
| `NoLaunchAfterSeal` | No admission is accepted or consumed after retirement sealed it, and one reservation never grants a second fork right. |
| `NoUnchallengedDrain` | No challenge is minted while a fork right is still open, and no empty observation is taken without one. |
| `EmptyAfterChallenge` | Every recorded empty observation is one a challenge of the log covers. |

R2 does not say the tool failed or did not run. It says the driver could not establish its outcome. `NoSecondStart` and `OneResultPerCall` require the harness to leave the call settled even if its actual result becomes available later.

Each witness shows that the runs reach a state a property must survive: `duplicateAcknowledged`, `staleDriverActive`, `attachedAfterReconcile`, `attachedWhileStarting`, `mayHaveRunMarked`, `checkpointCoversCall`, `cancelKilledRunning` and `notStartedReported`.

## The inductive invariant

`agentsessionInd`'s `IndInv` is `TypeOK and Bounds and P::Inv`.
Apalache checks three things: `IndInv` holds in the initial state; every step from any state where it holds leads to a state where it holds; and it implies each property.
So each property holds in every reachable state of the model at these bounds, at any depth.
`P::Inv` names no property, so the third check can fail: without its `InvSafety` group the first two pass and the third fails.

- `TypeOK` gives each variable a finite set, and `Bounds` keeps two of those ranges closed under a step: there are at most as many turns as committed deliveries, and at most as many call-planning replies as planned calls.
- `InvGateway`: an input to acknowledge is committed, and no delivery is sent more than its bound.
- `InvTurns`: no turn means no ended turn and no cancel; a cancelled turn has started; the newest turn, once cancelled, is over.
- `InvCalls`: calls that started, finished or have records were planned. A result has a status; a starting or not-started record means no process start, and a running, ok or cancelled one means one. A `may_have_run` has a recorded start or explicit settlement evidence. No `tool_started` follows `cancel_applied`.
- `InvDrivers`: a driver is idle exactly when it holds no epoch; two drivers never hold one epoch; what a driver sent or killed was planned; what a reconciled driver will mark has no record and started.
- `InvInbox`: one driver holds each epoch and sends a call's `Run` or `Kill` once in it; a `Run` of a started call is older than the `Run` that started it, so the executor refuses it as stale; a reconcile names started calls.
- `InvBusy`: a `Run` between its fenced write and the release holds a starting record of its own epoch, its call has no result and no start, nothing newer reached the session, and no newer driver has its `Reconcile` answer.
- `InvSafety`: the facts of the properties that no other clause implies, including that a present record beside a `may_have_run` result needs `unreachableSettled` evidence.

## What ties the replayed module to the proved step

The inductive check proves the properties of `protocol`'s `stepOnce` at this instance; it does not prove that `protocol` reads the log as the log model does, nor that `agentsession` takes the same transitions.
Three things tie them, all on scripted or sampled runs.

1. **`Agrees`**, in `agentsession`: every summary variable is its fold over the log; every read a guard makes equals its read over the log (`running`, `unseen`, `planned`, `turnOf`, `startedIn`, `finished`, `unfinishedStarted`, `cancelled(t)` for every started turn, `cancelAsked` while a turn runs, `newerThan(c, e)` for every call and epoch, compaction's guard, and the calls compaction would cover now); and each property and witness equals its definition over the log and `startList`.
   Every scripted run ends with `.expect(Agrees)`, and the deep stage samples it.
2. **The same seed.** The model this one replaced kept the log as its state, with the same step tree and pick domains, so with one seed the simulator made the same choices in both while their guards agreed, and the runs would part at the first guard or update that differed.
   A one-time comparison of every state of 8,200 runs of the two models (seeds `0x51a7`, `0x1`, `0x2` and `0x3` at 2,000 runs of 40 steps, and `TestSimulation`'s own `0x1234` at 200 runs of 60) found them equal.
3. **The guards' text**: the log model's conjuncts in its order, with only the reads replaced as the summary table says.

A path that no sampled run reaches is compared by none of these.
The 15-step defect below was such a path.

The witness runs of `agentsession` and of `agentsessionSim` at one seed must give the same trace statistics and the same count for each witness, which shows that `agentsession`'s `step` takes `stepWeighted`'s branches.
Run that pair again after any change to either step.

## Where each check runs

At `ci`, each scripted part runs the clean scenarios and checks one planted fault.
Separate Bazel targets typecheck the log, inductive, and simulation roots within the same 59-second deadline.
The inductive parts prove the inductive holds.
The simulator checks the holds and witnesses across 12,000 samples and searches the ten sampled fault patches separately.
`heldToolwrapNeverStartsTest` checks the deep-only `attachedWhileStarting` witness in the scripted suite by making the second driver reconcile a still-starting call.

At `deep`, sampling includes `attachedWhileStarting`.
It also checks `Agrees` and `summary-drifts` in `agentsession`, checks each fault of an inductive hold with the inductive checker, and searches with TLC in `agentsessionTlc` for witnesses and unresolved sampled faults.

These CI fault parts start at the catching sample of the full base-seed search.
They keep the base search's sample and step limits.

| Fault | Sample from seed `0x51a7` | Reproducer seed |
| --- | ---: | --- |
| `start-without-fenced-write` | 201 | `0x13dd76` |
| `reconcile-during-run` | 849 | `0x56cbf6` |
| `reconcile-starting-as-missing` | 2,690 | `0x114581d` |

Apply the fault's patch in a private checkout and set `property` to its `violates` name in the manifest.
Run the command from `tests/models/agentsession`. Quint reports the catching sample in the observation count for `true` and prints its seed on the `Use --seed` line.

```sh
quint run agentsession_sim.qnt --main=agentsessionSim --backend=rust --n-threads=1 \
  --seed=0x51a7 --max-samples=10000 --max-steps=40 --invariant="$property" --witnesses true
```

The clean `Agrees` control runs four consecutive parts of the 100-sample search at `0x51a7` with a 60-step limit.
Each part runs 25 samples. Its seed is the starting seed Quint reports for its first sample in the full search.
The first part also checks the patched counterexample at the original seed.

| First sample | Starting seed |
| ---: | --- |
| 1 | `0x51a7` |
| 26 | `0x5317c` |
| 51 | `0x9d242` |
| 76 | `0xe55e7` |

Random runs stay because the inductive check cannot show that a state is reachable.
They show that the properties are not vacuous (the witnesses), that a planted fault breaks its property and not only the invariant, that the summary agrees with the log (`Agrees`), and they check the holds on a second engine.
They sample the model, not the Go code: `TestSimulation` in `packages/daemon/internal/agentsession/sim` runs the real log, driver and executor under fault schedules and replays the model's runs against them.

The Go replay archive keeps all 200 sampled traces at seed `0x1234`. Five fixed prefixes cover `exRunCrash`, `resendReconcile`, `toolwrapDie`, `toolwrapGateClosed` and a late `exRun` after `settleLostRun` under the live lease. [`quint-replay-sample.sh`](../../../packages/daemon/internal/agentsession/sim/quint-replay-sample.sh) chooses the shortest matching prefixes from pinned pools. Every test part checks the same action census; each trace is replayed by one part.

## Scripted runs and the defect random runs missed

The `run` definitions at the end of `agentsession` are fixed traces of the same paths.
`runAfterResultRefusedTest` is a 15-step trace found by reasoning toward the inductive invariant: a `Run` dies before its fenced write and leaves its call a `not_started` result; the executor deletes the record; a newer epoch's queued `Run` of the call then reached the executor and started the tool, breaking `NoSecondStart` and `NotStartedOnlyWithoutStart`.
The fenced write now refuses a call whose `tool_started` or result the log holds, as the session log does (`ErrStarted`, `ErrResultExists`), and the scripted run holds both properties to its end.
`mayHaveRunAfterRegistrationExpiryTest` first attaches a live record after driver takeover, with no `may_have_run`. It then expires the executor route while the record is still running. `mayHaveRunAfterFailedStopTest` loses confirmation of the queued stop and then acquires the session under a new lease without reconciling or starting the settled call again. In both runs the tool exits and its executor collects the local outcome and deletes the record; the log still has exactly one `may_have_run` result and the tool starts only once.

The Go trace replay injects these failures at the driver boundary and exercises the fenced result write and late executor collection against the real log. It does not simulate registry heartbeats or stop retries; the driver tests cover those paths.

`endsTurnTwoResults` starts two calls from one reply, marks the first as turn-ending, and collects both results.
It requires no turn end on the first result and exactly one `done` end, without a further model call, on the last result.
`failedEndingToolKeepsTurnOpenTest` checks that an ending tool returning `not_started` does not end the turn. Only an `ok` result from an ending tool can end it, and only after all calls finish.

Random simulation did not find this trace, before or after the fix's fault was planted. On the log model with `start-without-log-refusals` applied, no run broke `NoSecondStart` in 10,000 samples of 40 steps on seeds 0x51a7, 0x1 and 0x2, in 10,000 samples of 60 and of 80 steps, or in 50,000 samples of 40 steps (seed 0x51a7); nor `NotStartedOnlyWithoutStart` in 10,000 samples of 40 steps. On this model, with the same patch, 10,000 runs of 40 steps found no violation either. Two other weightings (`exRunCrash` listed three times; also `toolwrapGateClosed` and `toolwrapDie` among the executor's steps) missed it on all three seeds, and the second stopped reaching `attachedWhileStarting`. A probe counted how far 10,000 runs got along the path: a `Run` crashed before its fenced write in 102, a newer epoch held the lease with that call unstarted in 51, a newer epoch's `Run` of the call was queued in 5, the call then had its result in 1, and the record was also gone in 0. A sampled run is no evidence for a path this narrow; the inductive check over every state is.

## Fault patches

The patches in [`faults/`](faults/) change the protocol modules or `agentsession.qnt`.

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
| `summary-drifts` | A model reply leaves the summary's `unseen` as it was. | `Agrees` |
| `end-after-first-result` | The driver ends the turn as soon as the turn-ending call returns. | `endsTurnTwoResults` before the last result |
| `extra-model-call` | The driver calls the model again after emitting `turn_ended`. | `endsTurnTwoResults` after the last result |
| `fork-without-ticket` | A tool forks with no launch ticket consumed for its admission. | `NoUnticketedFork`, in `toolStartRecordsReaperTest` |
| `claim-after-seal` | A launcher takes a fork right that retirement sealed and revoked. | `NoLaunchAfterSeal`, in `lateForkRefusedAfterSealTest` |
| `second-claim-allowed` | One reservation hands out its fork right twice. | `NoLaunchAfterSeal`, in `duplicateReservationGivesNoNewRightTest` |
| `drain-with-open-right` | `ConfirmDrained` mints its challenge while a fork right is still open. | `NoUnchallengedDrain`, in `openRightBlocksDrainTest` |
| `empty-without-challenge` | The kill and the populated-zero read run with no challenge, so an observation nobody asked for becomes evidence. | `EmptyAfterChallenge`, in `emptyWithoutChallengeRefusedTest` |
| `turn-from-input-after-stop` | A turn starts on an input the stop's cut already took. | `NoTurnFromInputAfterStop`, in `preCutEndsAndPostCutContinuesTest` |
| `stopped-turn-calls-model` | A stopped turn calls the model again. | `NoTurnFromInputAfterStop`, in `stoppedTurnRefusesModelRequestTest` |
| `refusal-forgotten` | A refused completion drops the inputs it was settling. | `NoLostInput`, in `refusalRestoresInputsThenRetriesTest` and `refusalWithOutstandingChildTest` |
| `result-counts-as-evidence` | A call's result counts as evidence that its process ended. | `NoLiveProcessAtStopComplete`, in `resultIsNotProcessEvidenceTest` |
| `complete-without-evidence` | The stop completes with no process evidence at all. | `NoLiveProcessAtStopComplete`, in `resultIsNotProcessEvidenceTest` |
| `stale-report-counts` | A reaper report from an earlier cycle settles the current one. | `NoLiveProcessAtStopComplete`, in `oldReportCannotCoverSecondCycleTest` |
| `replacement-reaper-counts` | A replacement reaper reports for a generation it never watched. | `NoLiveProcessAtStopComplete`, in `replacementReaperCannotCoverLostGenerationTest` |
| `cgroup-report-after-settle` | A cgroup receipt minted before a new instance settles the new one. | `NoLiveProcessAtStopComplete`, in `oldCgroupReceiptCannotCoverNewInstanceTest` |
| `cgroup-report-while-alive` | The kill leaves the processes alive and the empty read ignores them. | `NoLiveProcessAtStopComplete`, in `cgroupCoversLostGenerationTest` |
| `start-in-retired-instance` | A tool starts in the cgroup instance retirement closed. | `NoStartInRetiredInstance`, in `oldCgroupReceiptCannotCoverNewInstanceTest` |
| `serial-stop-requests` | A Stop request is refused while another is pending. | `NoTurnFromInputAfterStop`, in `overlappingStopsLaterAnswerFirstTest`, `overlappingStopsEarlierAnswerFirstTest` and `overlappingStopsGroupChallengesTest` |
| `run-crash-admits-during-stop` | `exRunCrash` admits during a pending Stop whenever the instance is not yet retired. | `NoLaunchAfterSeal`, in `runCrashDuringStopAdmitsNothingTest` |
| `fence-leaves-open-calls` | A fence leaves a planned call of the fenced incarnation with no result. | `FenceClosesOpenCalls`, in `reaperLossThenFenceClosesCallTest` |

Each `//tests/models:control_agentsession_inductive_*` target applies one patch from [`proof-controls/`](proof-controls/) and runs that obligation with Apalache. It requires a counterexample to that obligation, including the second state for a failed preservation step. A timeout or missing verdict fails the target. Separately, `//tests/models:agentsession_proof_controls_apply` checks that each control and every registered fault still apply. Each hunk must match exactly one place in its file, the place git applies it, and all its edits must lie in one module. In a file with more than one module, and wherever git applies a hunk off its stated line, the hunk's header must name that module exactly. Each section of a patch edits a different file, the one git checks for it, and a patch holds nothing else but git headers and `#` comments before its first section, so a binary section or a second section for one file is refused. A `\ No newline at end of file` marker must end its side of the last hunk in its section, since git joins the marked line to any later line of that side; Here and wherever a control or fault patch is applied (`control-run.sh` and the models runner), git runs with whitespace ignoring and fixing off, no inherited `GIT_` variable, no user or system config, no attributes file, and no repository (`GIT_DIR` names a path under `/dev/null`, which cannot exist), so neither git's settings nor the checkout's attributes, such as `text` or `core.autocrlf`, can move a hunk or change the edit. `control-run.sh` applies each patch to private copies of the files, puts each result in place by a rename from a new file beside it, and on exit, or after the summary fault, restores the saved files byte for byte the same way instead of reversing the patch, whose reverse the check does not place. Before each put, it checks again that every path is still a regular model file reached through real directories; if it cannot restore the files, it fails and keeps the saved originals. A patch may not declare a mode other than a regular file's, and a model file may not be a symlink outside `bazel test`, since git patches a link as a link; under `bazel test` the controls run in a `cp -RL` copy, where every file is regular. No hunk may create or delete a file, name two different files, change a file's mode or name, edit a line outside every module, or add or remove a line where a module starts or ends, so no control can move a fault's edit into another module. So that the module of each line is exact, the check refuses a model file that breaks the layout these files use: each module starts with `module NAME {` and ends with `}` alone, both at column 0, with no block comments, no string that continues on a later line, no carriage return before the end of a line, and no code between modules. The check ignores the text inside strings and `//` comments. Quint accepts other layouts; this check does not. Finally, whatever git's parsing does, the check applies each patch to a copy of the files git checked and compares each file before and after: it must hold the same modules in the same order and keep the layout, its text outside every module must not change, and exactly one module must change, the one the section's hunk headers name.

Each of the twelve faults on a property also breaks `IndInv`.
The runner applies each test-stage patch and reruns its named scripted run, which must fail.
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
- During ordinary recovery, a driver that acquires a session with started calls and no result waits for `Reconcile` and resends it when a restarted executor drops it. A fenced driver may settle a started call without an outcome after registration expiry or an unconfirmed stop, even if its record still exists.
- `AppendResult` commits nothing for a call that already has a `tool_result`, a `may_have_run` one included.
- A compaction covers to an exchange boundary: no call whose reply is before it has its result after it.

## What the model leaves out

- Postgres does not fail, and `NOTIFY` is not modelled: a driver reads the log as it stands. In one epoch a driver's own `Run` is the only source of a `tool_started`, and `Load` after `Acquire` reads every one committed before, so a later view changes none of its decisions.
- `acquire` reads the whole log, where the contract's `Load` reads the newest checkpoint and the events after it. The checkpoint takes no part in recovery here, so the model cannot see a resume that loses an input or a call the checkpoint covers; `CheckpointKeepsPairs` is what keeps a covered call's result inside the covered part.
- Time: a session lease runs out by `pause` or `expireOrphan`. Executor-registration expiry and an unconfirmed stop are modeled as inputs to the settlement action; neither heartbeat intervals nor stop retry timing are modeled.
- The executor's process start time check against a reused pid, and the 30-second bound on `toolwrap`'s answer.
- The executor's `markLost`: a running record whose `toolwrap` and tool are both gone becomes exited with its end unknown, and its result has status `error`. The model has no action for it; such a call is still recorded exited, so no property depends on it.
- A release failure inside a live `Run`: `toolwrap` ends before the go line, the executor removes the record, and the call is then missing, so the next driver marks it may-have-run. The model has no action for it; marking a call that never ran as may-have-run is conservative, so no property depends on it.
- A `Reconcile` that reaches a starting record after its `toolwrap` died and before the follower's `markLost` drops the record and reports the call missing, so the driver marks it may-have-run. The model has no action for that race, in which the follower loses; marking a call that never ran as may-have-run is conservative, so no property depends on it.
- Deadlines, provider errors and fallbacks, documents, subagents and the child-end outbox, Envoy, and ACP streaming.
- A compaction covers to the newest boundary that splits no pair; the core may choose an older one.
- The proof covers this instance's bounds, not every number of drivers, calls, deliveries, epochs and crashes.

## Run each check

Install the pinned tools as [Tools](../README.md#tools) says (`tools --java` for Apalache), then, from the repository root:

```sh
MODELS_JAVA=1 go -C tools run ./models/cmd/models run agentsession --depth ci --enforce-limit
quint typecheck tests/models/agentsession/agentsession.qnt
quint typecheck tests/models/agentsession/agentsession_ind.qnt
quint typecheck tests/models/agentsession/agentsession_sim.qnt
quint test tests/models/agentsession/agentsession.qnt --main=agentsession \
  --backend=typescript --seed=0x51a7 --max-samples=10000
bash tests/models/agentsession/steps-agree.sh tests/models/agentsession/protocol.qnt \
  tests/models/agentsession/agentsession_ind.qnt tests/models/manifest.json \
  tests/models/agentsession/agentsession.qnt
bash tests/models/agentsession/proof-controls-applies.sh
```

To replay the sampled steps against the Go harness, set `LEGION_TEST_PG_DSN` to an isolated PostgreSQL instance:

```sh
GOFLAGS=-p=2 go -C packages/daemon test ./internal/agentsession/sim -run '^TestSimulation$/^quint$' -count=1
```

The inductive check runs against an Apalache server of its own, on a port no other run uses:

```sh
JVM_ARGS='-Xmx3g -Xss16m' "$QUINT_HOME/apalache-dist-$APALACHE_VERSION/apalache/bin/apalache-mc" server --port=28822 &
quint verify tests/models/agentsession/agentsession_ind.qnt --main agentsessionInd --server-endpoint localhost:28822 \
  --inductive-invariant IndInv --invariants NoLostInput OneResultPerCall NoSecondStart FencedWrites \
  CheckpointKeepsPairs MayHaveRunOnlyWithoutRecord NoStartAfterNewerReconcile NoStartAfterCancel \
  NotStartedOnlyWithoutStart
```

The witness pair, and `Agrees` over sampled runs:

```sh
W='duplicateAcknowledged staleDriverActive attachedAfterReconcile mayHaveRunMarked checkpointCoversCall cancelKilledRunning attachedWhileStarting notStartedReported launchRightOpen drainChallenged'
quint run tests/models/agentsession/agentsession_sim.qnt --main=agentsessionSim \
  --backend=rust --n-threads=1 --max-samples=10000 --max-steps=40 --seed=0x51a7 --witnesses $W
quint run tests/models/agentsession/agentsession.qnt --main=agentsession \
  --backend=rust --n-threads=1 --max-samples=10000 --max-steps=40 --seed=0x51a7 --witnesses $W
quint run tests/models/agentsession/agentsession.qnt --main=agentsession \
  --backend=rust --n-threads=1 --max-samples=10000 --max-steps=40 --seed=0x51a7 --invariant=Agrees
```

For a full `deep` run on a build worker, supply the [declared model tools](../README.md#tools), then run `MODELS_JAVA=1 go -C tools run ./models/cmd/models run agentsession --depth deep`.
Add `--stage exhaustive` to run the TLC searches and their inductive baseline without simulation.
