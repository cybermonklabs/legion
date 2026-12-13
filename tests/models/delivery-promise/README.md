# Delivery promise

This model specifies the delivery promise of Envoy's native delivery: fan-out's durable copies from ENVOY_NOTIFICATIONS into ENVOY_MAILBOXES, and each session's catch-up and live delivery from its mailboxes.
[`delivery_promise.qnt`](delivery_promise.qnt) holds it; module `promise` holds the state and the actions, and module `deliveryPromise` the initial states, the step and the properties the manifest checks.

## What it covers

- Durable copying in source order: one fan-out process handles each record of the notification stream in turn, copies it to each mailbox under the mailbox fence, then stores its checkpoint and eligibility state in one batch conditional on the owner key's revision, and only then acknowledges the source.

- The stored follow cut: registration, follow and retirement records are records of the notification stream, and fan-out applies each at its position, so a message is copied only to the contexts whose records before it admit it.

- The owner key and the two stream fences: a takeover wins the owner key, installs the copy fence and the mailbox fence, activates the owner key and recovers the checkpoint; the former owner keeps running and each write it then makes is refused.

- Client catch-up and live delivery: a client buffers live frames within a window of one, handles a frame whose predecessor is its `mailbox_seq`, repeats catch-up from its durable position on a full window or a failed predecessor check, and runs the heartbeat tail check, a read that also catches a lost tail republish.
  A frame names the current `mailbox_stream_id`, and while the client holds another, the frame only waits in the buffer and starts a read that takes the new identity, so no frame's sequence is compared with a position of another stream.

- A change of scope: the library registers the wider context N, stops O's handler, and N reads its merged view (O's mailbox above O's floor, and its own) until `read_seq` reaches its registration marker, its activation point; the library then retires O.

- A restore, in one of two forms.
  A restore of ENVOY_MAILBOXES under a new `mailbox_stream_id` whose next messages reuse lost sequences comes together with a restore of ENVOY_NOTIFICATIONS that loses its newest message records, and each registered mailbox gets a `stream_replaced` marker, whose `store_loss` gap covers only the messages whose source and every copy in the session's mailboxes are lost.
  A copy that another mailbox of the session kept reaches the context through its merged view, so the loss of the context's own copy is no store loss.
  The new identity's recovery record names `restored_through`, the restored stream's last sequence, and catch-up's tail answer names it with the identity, so the client knows that the restore kept each message at or below it.
  A restore of `envoy_fanout` returns its checkpoint and its context and follow state to an older checkpoint, stops the old writers and starts the owner's process again from that checkpoint.
  After either, fan-out rebuilds from a source at or before the oldest source whose copies the mailbox stream may lack, never from a newer checkpoint or position, and writes new records only after the rebuild.
  The rebuild applies again the context records it passes, and it stores once more a copy that the mailbox stream holds, a repeat that the receiver's digest record answers as already applied.
  Once the rebuild passes the restore boundary, fan-out writes a `rebuild_complete` marker in each registered mailbox.

- A restart of the owner's process with the streams kept: ENVOY_MAILBOXES, ENVOY_NOTIFICATIONS and `envoy_fanout` stay as they are, and the process keeps the owner key, with no takeover.
  The restarted process knows no position beyond its checkpoint, so its position and its context and follow state return to the checkpoint's, it handles again each source it had passed after the checkpoint, and the copy-id check drops each copy the mailbox stream holds.
  A restore after the restart rebuilds up to the checkpoint, the source the restarted owner had reached, and normal copying after `rebuild_complete` handles the sources after it, so no copy between the checkpoint and the position reached before the restart is lost.

- Activation after a restore of ENVOY_MAILBOXES: under the new identity, a context's activation point is its registration marker in force when that marker is stored above `restored_through`, as for a registration that fan-out applies after the rebuild, and otherwise the first `rebuild_complete` marker above `restored_through`.
  A kept marker, at or below `restored_through`, activates no context, so a context reads its merged view, and the copies the other mailboxes of its session kept, until the rebuild completes.

- Retention: copies expire by their TTL, and a read whose watermark is older than the retention clock reports a `retention` gap.

- Absence: the partition owner retires the context of a session away for the retention period, under the copy fence and the rule in force; the session's next tail check registers it again with a `context_retired` gap.

- Repository authority: the owner writes pass records under the copy fence, a repository source waits for the pass that decides its project's freshness, and a stale project withholds the source with a `repository_withheld` marker.

## Profiles

Each run starts from one profile, which fixes its contexts, its starting state and the environment events it may take.
The protocol's own actions run in every profile.
A run takes each environment event at most as many times as the profile's `budgetsOf` allows.

| Profile | Contexts at the start | Environment events |
| --- | --- | --- |
| `window` | O (s1) and R (s2), both on topic A | two A messages, one lost live frame, one stalled handler |
| `takeover` | O on A | a follow of B by O, B messages, one takeover by term 2, one optional authority pass |
| `move` | O on A; N registers on A and B | two A or B messages, N's registration, O's retirement |
| `restore` | O on A, after it handled two direct messages | one direct message, N's registration, one restore of both streams or of `envoy_fanout` |
| `restartRestore` | O on A, after it handled two direct messages | one direct message, N's registration, one restart of the owner's process, then one restore of both streams |
| `restartFanoutRestore` | O on A, after it handled two direct messages | one direct message, N's registration, one restart of the owner's process, then one restore of `envoy_fanout` |
| `authority` | R on the repository topic G | two G messages, one clock tick, one optional pass |
| `absence` | O on A | two A messages, one absence, one tick, one expiry, one absence retirement |

The two restart profiles restart the owner's process only where it had passed a source after its checkpoint, between a copy step and its commit, because a restart anywhere else changes nothing.
Each takes its restore only after the restart.

The scenario tests (`run ...Test`) each walk one path of a profile, most of them a path that a planted fault breaks.

## Properties

Each property is a non-temporal invariant with no `stage`, so `simulate` samples it and TLC decides it.

| Property | Kind | What it checks |
| --- | --- | --- |
| `deliveredOrGap` | hold | Once every session is quiescent, each eligible message is delivered or has an explicit gap: `retention`, `store_loss`, `context_retired` or `repository_withheld`. |
| `othersUndelayed` | hold | A session's promise holds once fan-out and that session's own clients are quiescent, whatever another session's full or stalled window does. |
| `windowNoLoss` | hold | No context's `mailbox_seq` passes a copy of its own mailbox that its session neither handled nor has a gap for. |
| `quietFollowApplies` | hold | Each process that believes it is active holds every follow record below its position, so an accepted quiet follow applies after takeover. |
| `formerOwnerRefused` | hold | The checkpoint stored after the owner key's last write is the owner's, and each fan-out write in either stream carries the term of the fence in force where it landed. |
| `ackAfterDurable` | hold | The acknowledged sources are at or below the newest checkpoint stored, which a restore of `envoy_fanout` can return to an older one, and their copy steps completed. |
| `sourceOrder` | hold | Each session's copies and source markers appear in its mailboxes in source order, apart from the repeats a rebuild stores. |
| `deliveredSeen` and the four `...GapSeen` | witness | A settled state with a delivered message, or with a gap of each kind. |
| `quietFollowAfterTakeoverSeen` | witness | The new owner copied a message that only the quiet follow admits, and s1 holds it. |
| `mergedViewSeen` | witness | N delivered, through its merged view, a copy only O's mailbox holds and O never handled. |
| `tracesDecode` | hold, Go | [`TestEachOutcomeTraceDecodes`](../../../packages/envoy/modelreplay/deliverypromise/trace_test.go) generates one ITF trace of each outcome and one of the `restartRestore` profile, and decodes each through `modelreplay`'s reader. |

## Assumptions

Fairness: the fan-out processes' copy, commit and acquisition steps, the rebuild after a restore, a pass while a repository source waits for one, and each client's reads, live frames, heartbeat, reconnection, recovery from a stalled handler and the library's completion of a change of scope are weakly fair.
Publishing, frame loss, stalls, absence, takeover, restart, restore, expiry, the clock, the absence retirement and passes no source waits for are not.
A run is quiescent where no fair action is enabled, and `deliveredOrGap` and `othersUndelayed` check the promise there, so each is an invariant that stands for the promise under that fairness.
`settled` and `quiescentFor` read the guards the fair actions use, so a fault that changes a guard changes quiescence with it.

Retention: one tick of the clock stands for the mailbox retention.
A copy stored before the last tick may expire.
A read spans no tick, standing for the margins D and 2S of the watermark rule, and a read whose watermark is older than the clock reports a `retention` gap that covers each expired copy it passes.
A new context takes the older watermark of its registration's and O's, and none when O's position names an old stream.

Message ids: a copy's id is its mailbox, its kind and its source, and fan-out drops a write the mailbox stream already holds, as the stream's duplicate window drops a copy with the same deterministic id.
The rebuild after a restore is the exception: it stores each copy of the sources it passes once more, as a rebuild can.
Each session's digest record is keyed by the source, so a copy handled through another mailbox, or handled again after a rebuild, is a repeat.
The records fan-out stores carry no message id; the fences condition them instead.

Repository authority: an epoch of the clock is the 60 seconds of the freshness rule, so a pass in the source's epoch before it was stored at most 60 seconds before the source.
The set in force maps the repository to project P, which R's scope sees.

## What it leaves out

The model has one partition, one repository, two sessions and three contexts, and no role mailboxes.
A restore of ENVOY_NOTIFICATIONS loses only message records, never a registration, follow or retirement record.
A restore of `envoy_fanout` returns the checkpoint and the context and follow state, not the KV revisions: no profile with a restore takes a takeover, and a restart keeps the owner key, so the owner key of each older checkpoint is the one in force, and the restore stops every writer that holds a revision.
The rebuild after a restore stores no registration marker again, so a context whose registration fan-out applied before a restore of ENVOY_MAILBOXES activates at `rebuild_complete` also where its marker was lost, and the model has no lost marker that the rebuild stores again above `restored_through`.
Normal copying drops a write that the mailbox stream already holds also after a restore, though the stream's duplicate window does not hold across one.
So where a restarted owner applies again a registration whose marker a restore of ENVOY_MAILBOXES kept, the model stores no marker again above `restored_through`: the context gets no `rebuild_complete` and reads its merged view, its own mailbox included, from then on.
No source expires before fan-out copies it.
Moves only widen scope, and no context unfollows.
It leaves out the 24-hour context rewrite, fence refresh, liveness, AckWait and outstanding pulls, the catch-up service's admission queue and context cap, dead letters, the `outcome` and `repeats` fields and the crash of a host handler between its effect and its receipt.
The authority writer's change records and repositories that share a key are not modelled.
Each profile takes its own environment events, so the model does not combine, for example, a takeover with a restore.

## Planted faults

Each patch under [`faults/`](faults/) applies with `-p1` and gives a counterexample of the property the manifest names.

| Fault | Property | What it breaks |
| --- | --- | --- |
| `full-window-loses-work` | `windowNoLoss` | A full window advances the position past the frames it discards. |
| `ack-before-copy` | `ackAfterDurable` | The source is acknowledged before its copy step. |
| `quiet-follow-on-later-traffic` | `quietFollowApplies` | The state batch carries eligibility changes only with message traffic. |
| `stale-owner-commit` | `formerOwnerRefused` | The state batch does not check the owner key's revision. |
| `tail-without-heartbeat` | `deliveredOrGap` | The heartbeat does not compare the tail with the position, so a lost tail republish is never read. |
| `withheld-without-gap` | `deliveredOrGap` | A stale-authority source is withheld with no `repository_withheld` marker. |
| `inherited-source-seq-skip` | `deliveredOrGap` | N inherits O's `source_seq` and skips copies at or below it. |
| `live-before-activation` | `deliveredOrGap` | N handles a live frame before its activation point. |
| `floor-under-old-stream-id` | `deliveredOrGap` | The merged view takes O's `mailbox_seq` as its floor under an old `mailbox_stream_id`. |
| `rebuild-from-newer-checkpoint` | `deliveredOrGap` | The rebuild after a restore starts from fan-out's checkpoint, newer than the restored mailbox stream, so a lost copy whose source survived is never written again. |
| `fanout-rebuild-from-newer-position` | `deliveredOrGap` | After a restore of `envoy_fanout`, the owner's process goes on from its newer pre-restore position with the restored, older context state, so a registration applied after the restored checkpoint is lost. |
| `activation-at-kept-marker` | `deliveredOrGap` | After a restore of ENVOY_MAILBOXES, a context activates at its registration marker that the restore kept, at or below `restored_through`, and leaves its merged view before its `rebuild_complete`, so it misses a copy of a lost record that only another mailbox of its session kept. |
| `restart-keeps-pre-restart-position` | `deliveredOrGap` | After a restart, the owner's process keeps the position it had reached before the restart with the checkpoint's context state, so it skips the sources between its checkpoint and that position, and a registration it had applied there is lost. |

Simulation at the `ci` seed reaches each fault's counterexample within the first 750 runs, except that of `inherited-source-seq-skip`, which comes after about 5,000 runs, within the 10,000 runs `ci` samples.
`restart-keeps-pre-restart-position` gives its counterexample after about 730 runs.

## Traces

[`TestEachOutcomeTraceDecodes`](../../../packages/envoy/modelreplay/deliverypromise/trace_test.go) runs each trace module of the model with `modelreplay.Quint`, seed `0x51a7`, 300 samples and 60 steps, and reads the ITF trace it writes through `modelreplay.ReadITF`.
A trace module starts from one profile and stops the system once a settled session holds a message with its outcome, then repeats that state, so the longest trace, which Quint writes, reached the outcome.
`restartTrace` starts from `restartRestore`, whose D1 and D2 are delivered from the start, so it stops only at a settled state after the restore, and the test checks that its trace takes the restart, the restore and a step of the rebuild, in that order, before it stops.
The test checks that each state decodes, that the trace stops at a settled state holding the outcome and only repeats it afterwards, and that each `fate` entry names a session and a message of the decoded stream.
Install the pinned Quint tools as [Tools](../README.md#tools) says, then run `go -C packages/envoy test -count=1 -run '^TestEachOutcomeTraceDecodes$' ./modelreplay/deliverypromise` from the repository root.

## Bounds

The window holds one frame, two owner terms exist, the clock ticks at most once, and each profile's budgets cap its environment events.
Every sampled run stops within 32 steps, at quiescence once the budgets run out.
These counts of distinct states that sampled runs of each profile visited are a lower bound on what TLC explores, about 48,600 states in all.
Each `restore` row samples that profile with one form of restore, and counts the states before the restore too; each restart row counts the states before the restart too.
The `window`, `move`, `absence` and `envoy_fanout` counts had stopped growing; the others still grew slowly at the last batch of runs.

| Profile | Sampled runs | Distinct states |
| --- | --- | --- |
| `window` | 8,000 | 1,469 |
| `takeover` | 8,000 | 4,189 |
| `move` | 8,000 | 3,238 |
| `restore`, both streams | 6,000 | 14,387 |
| `restore`, `envoy_fanout` | 6,000 | 3,761 |
| `restartRestore` | 6,000 | 9,693 |
| `restartFanoutRestore` | 6,000 | 3,690 |
| `authority` | 2,000 | 5,936 |
| `absence` | 6,000 | 2,228 |

The `ci` depth samples 10,000 runs of 40 steps at seed `0x51a7` and runs TLC with two workers and a 2G heap; at that seed every planted fault gives its counterexample within the first 5,100 samples, and TLC, not the sample, decides each property.
`deep` samples 200,000 runs at a new seed each time.
