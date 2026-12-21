# Agent-session fork and rewind model

`protocol.qnt` defines a parent session P, an explore fork F, and a task child K. `agentsession-fork.qnt` instantiates the protocol with two drivers, two original wake inputs, one executor call, one child, one fork, two rewind requests and two driver crashes. A task's driver-side `tool_started` is separate from the one executor call.

## What each part stands for

| Model | Harness |
| --- | --- |
| `pLog`, `fLog`, `kLog` | Per-session sequence maps. Empty entries are unused slots. P's log is append-only. F's first checkpoint and its row appear together; K starts with its task input. |
| `lineAt`, `treeAt` | The historical lines as constructed by the tree, and the lines a checkpoint reader reconstructs using the target and coverage boundary. Both retain lines for old events. Neither scans a log list. |
| `forkSeq`, `forkPrefix` | The committed source point and the fork checkpoint's copied window, represented by the source sequence numbers. |
| `pendingRewinds`, `targets`, `written` | The queue of committed requests and each one's target and completion record. A new request observes the current head. The model counts duplicate checkpoint writes, not repeated client messages that write nothing. |
| `pendingInputs`, `activeInputs`, `listed` | An acknowledged wake input waits, belongs to the open turn, or has been listed by one turn end or one rewind. |
| `sources`, `previousSeq`, `originalSeq` | The input source, the delivery copied by this checkpoint, and its first delivery. A `child_end` names K, the only child; it retains this identity when copied. |
| `callStatus`, `turnStatus`, `turnAt` | The executor record, each turn's lifetime, and the turn to which each committed event belongs. A rewind remembers which turn was open at its request. |
| `childParentSeq`, `outbox`, `closeOwed` | The task's start in P and the close work the driver must finish even when a different driver takes over. A child that already ended needs no close. |
| `runEpoch`, `holder`, `leaseEpoch`, `leaseLive` | The executor's outstanding command and the session's lease. A paused holder cannot write after expiry, and an old command cannot start a process in a new epoch. |

## Properties

| Property | Check |
| --- | --- |
| `ForkReadsFixedPrefix` | The fork holds the historical line at its chosen point, not the current head's line. |
| `NoStartAfterRewind` | No tool start commits while a rewind waits. |
| `AbandonedTurnOffLine` | The stopped turn has ended before the checkpoint. Its tail is absent and its kept events survive ordinary appends. An explicit later rewind may select an archived branch. |
| `RewindStopsChildren` | The close outbox does not skip K if K is off the selected line and has not ended. |
| `LineMatchesTree` | The checkpoint reader and the tree agree at P's head. |
| `InputsSurviveRewind` | Every acknowledged input is listed once or still outstanding. A cleared non-prompt gets one atomic replacement; a prompt gets none. No ordinary input may be committed after the request that lists it. A copy made by an earlier queued rewind may be newer than the later request, but its original delivery must predate that request. |
| `OneRewindPerRequest` | No request gets a second checkpoint, including after the writer crashes. |

The witnesses reach a fork during a turn, a rewind requested during a turn, a rewind directly into that turn, a rewind to an archived event, an input refused while a rewind waits, and a child closed by a rewind.

`queuedRewindsKeepCopyTest` checks the second rewind lists and replaces the first rewind's copy. `reappendsBothInputsTest` checks two copies in the same transaction. `reappendsKeptChildEndTest` and `reappendsAbandonedChildEndTest` keep or cut K's start and check that both cuts preserve the child-end delivery.

## Fault patches

| Patch | What fails |
| --- | --- |
| `start-during-rewind` | `NoStartAfterRewind`: an outstanding Run can commit before `cancel_applied`. |
| `rewind-before-turn-ends` | `AbandonedTurnOffLine`: the cut commits before the open turn ends. |
| `rewind-skips-children` | `RewindStopsChildren`: the outbox finishes without the owed close. |
| `inputs-during-rewind` | `InputsSurviveRewind`: a checkpoint lists an ordinary input newer than its request. |
| `covers-request-only` | `LineMatchesTree`: the checkpoint reader includes events from the stopped turn's tail. |
| `fork-reads-head` | `ForkReadsFixedPrefix`: the fork reads the live head rather than its chosen point. |
| `rewrite-after-crash` | `OneRewindPerRequest`: a new driver writes a second checkpoint for the same request. |
| `rewind-clears-unlisted` | `InputsSurviveRewind`: one cleared input is no longer outstanding and was never listed. |
| `rewind-drops-reappend` | `InputsSurviveRewind`: a listed submit loses its atomic replacement. |

## Rules the implementation must keep

The log serializes the head check, the pending-rewind guard, the checkpoint and its replacement inputs. The driver's close outbox is after that transaction and survives a crash. A client may select an abandoned event but not an event in a rewind gap. Open turn events only extend their current branch; no subsequent append can join a historical line.

`agentsessionFork` samples `stepWeighted`; `agentsessionForkInd` and `agentsessionForkTlc` use `stepOnce`. [`steps-agree.sh`](steps-agree.sh) checks that repeated branches change weight only. `IndInv` combines bounded state with historical line agreement, the stopped-turn cut, child outbox state, input accounting and completed rewind requests. The continuous-integration leg checks the baseline by induction and samples the witnesses and faults. The deep leg also checks the patched invariants by induction; TLC searches for witnesses and fault traces, but does not decide the holds.

```sh
bash tests/models/agentsession-fork/steps-agree.sh tests/models/agentsession-fork/protocol.qnt
go -C tools run ./models/cmd/models validate
MODELS_JAVA=1 go -C tools run ./models/cmd/models run agentsession-fork --depth ci --enforce-limit
```

On the shared four-CPU worker, Apalache reached the preservation phase but did not finish before the configured deadline. The inductive stage took 240.3 seconds wall and 199.3 seconds of checker CPU, including the server. The measured peak resident set for the whole command was 1,095,224 KiB; it is not a separate server reading. This run did not prove the seven holds.

## What the model leaves out

Source sequence numbers represent window content. The model does not render provider messages, compact the window, allocate worktrees or run a shell. It does not model F's subsequent turns or K's tool execution. The single administrative event represents request types allowed in the gap between the driver's read and its rewind write. Pause and crash keep the durable logs and effect records; the model does not assign wall-clock durations to leases or process exits.

The lease model permits four epochs (two drivers plus two crashes). It does not model duplicate client messages that return the first result without appending an event.
