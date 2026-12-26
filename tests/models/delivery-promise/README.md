# Delivery promise

This model specifies the delivery promise of Envoy's native delivery: fan-out's durable copies from ENVOY_NOTIFICATIONS into ENVOY_MAILBOXES, and each session's catch-up and live delivery from its mailboxes.
[`delivery_promise.qnt`](delivery_promise.qnt) holds module `promise`: the state, the actions and the body of each property.
[`delivery_promise_checks.qnt`](delivery_promise_checks.qnt) holds module `deliveryPromise`: the initial states, the step, the properties of the base descriptor and every scenario test.
[`delivery_promise_traces.qnt`](delivery_promise_traces.qnt) holds the nine trace modules read by the Go replay tests.

## What it covers

- Durable copying in source order: one fan-out process handles each record of the notification stream in turn, copies it to each mailbox under the mailbox fence, then stores its checkpoint and eligibility state in one batch conditional on the owner key's revision, and only then acknowledges the source.

- The stored follow cut: registration, follow and retirement records are records of the notification stream, and fan-out applies each at its position, so a message is copied only to the contexts whose records before it admit it.

- The owner key and the two stream fences: a takeover wins the owner key, installs the copy fence and the mailbox fence, activates the owner key and recovers the checkpoint; the former owner keeps running and each write it then makes is refused.

- Client catch-up and live delivery: a client buffers live frames within a window of one, handles a frame whose predecessor is its `mailbox_seq`, repeats catch-up from its durable position on a full window or a failed predecessor check, and runs the heartbeat tail check, a read that also catches a lost tail republish.
  A frame names the current `mailbox_stream_id`, and while the client holds another, the frame only waits in the buffer and starts a read that takes the new identity, so no frame's sequence is compared with a position of another stream.

- A change of scope: the library registers the wider context N and writes N's position from its registration on, under the `mailbox_stream_id` current then; it stops O's handler, and N reads its merged view (O's mailbox above O's floor, and its own) until `read_seq` reaches its registration marker, its activation point; the library then retires O.

- A restore, in one of three forms: of both streams, of ENVOY_NOTIFICATIONS alone, or of `envoy_fanout`.
  A restore of ENVOY_MAILBOXES under a new `mailbox_stream_id` whose next messages reuse lost sequences comes together with a restore of ENVOY_NOTIFICATIONS that loses its newest message records.
  A restore of ENVOY_NOTIFICATIONS alone keeps the mailbox identity, its messages and its fences; the stream may lose any record above the snapshot, a registration record included, and since the context-records bucket keeps every context record, its source lands each lost one again above `restored_through`.
  Where the library registers N again after that restore and before the source lands N's lost records, the source lands N's head alone: the replacing registration, at a revision of its own above `context_records_through`, so fan-out never applies the registration it replaced.
  After either restore of ENVOY_NOTIFICATIONS, a context is affected when its head key holds a value other than a creation record when fan-out adopts the restored stream's identity, whether or not fan-out had applied its registration and whatever registration replaced an earlier one: the rule of version 62 of the native delivery design.
  Fan-out's read of every head key at that point decides the set, with no test of when a registration committed; a context first registered between the restore and that read gets a marker too, and the model takes the read in the restore's own step, so no context registers in between.
  The head holds a value for a context registered at the start and for one with any context record stored at or below `context_records_through`, which the model reads as the bucket's revision at the restore, for which the stream's length then stands (`affectedBy`).
  Each affected context gets one `stream_replaced` marker, before its first copy of a source above `restored_through`:

  - at the restore, the live owner stores one in the mailbox of each context that its applied records register before the source it had reached, so also of a context registered after O's activation that it had applied;

  - after a restore that puts back an older mailbox fence, the forced restart stores them at once only for the contexts its checkpoint registers;

  - fan-out stores the marker of every other affected context right after the registration marker of the registration it applies after the restore, a registration whose record the source landed again included, and a registration that replaced one committed before the restore.

  A context whose head key held no value at that read registers after it, lost nothing, and gets no marker.
  A marker's `store_loss` gap covers only the messages that its context accepts, that its session has not handled, and whose source and every copy in the session's mailboxes are lost.
  Its first sequence is `restored_through` + 1 in every mailbox, never the sequence of the copy after it; the model leaves a marker's sequence fields out and keys it by its mailbox and kind, one in each mailbox for the run's one restore.
  A copy that another mailbox of the session kept reaches the context through its merged view, so the loss of the context's own copy is no store loss.
  The new identity's recovery record names `restored_through`, the restored stream's last sequence, and catch-up's tail answer names it with the identity, so the client knows that the restore kept each message at or below it.
  A context whose position names an older `mailbox_stream_id`, as a context registered before the restore does, reports a `stream_replaced` gap at its first read under the new identity, and that gap gives `store_loss` to the messages a marker of its context covers.
  A restore of `envoy_fanout` returns its checkpoint, its context and follow state and its owner key to those of an older checkpoint's snapshot.
  Where that owner key is the one in force, it stops the old writers and starts the owner's process again from that checkpoint; where it is an older one, the owner stops, as a forced stop below says.

- Rebuilding after a restore: fan-out rebuilds from a source at or before the oldest source whose copies the mailbox stream may lack, never from a newer checkpoint or position, and writes new records only after the rebuild.
  The rebuild applies again the context records it passes, and replays each source's writes: the mailbox stream drops each copy whose id its duplicate window holds, which a restore keeps, so the rebuild stores again only a copy that the restore lost, or one that expired, which is then a repeat that the receiver's digest record answers as already applied.
  A registration marker counts as stored only above `restored_through`, at a registration's own place too: after a restore of ENVOY_MAILBOXES its id takes in the rebuild's recovery, so a marker that the restore kept holds no store of it, and the replay stores it again, at most once, since a second store under the same id is a duplicate.
  Once the rebuild passes the restore boundary, fan-out writes a `rebuild_complete` marker in each registered mailbox, and just before it the registration marker of the registration that context had in force at the boundary, naming the pair that registration resolves to.
  That end-phase marker is always a new message, with a place of its own in its id: it is written whether or not a marker of that pair already stands, after a restore of either stream, of both, and of `envoy_fanout` alone, at any age of the registration, so also for O's, which predates the stream and names the pair of no record (the model's pair 0).
  A registration whose record a restore of ENVOY_NOTIFICATIONS lost resolves to the position where the source lands it again; one that a later registration replaced before then never resolves, and its mailbox gets its `rebuild_complete` alone.
  A registration whose resolved pair lies above the boundary, because it committed there or its lost record landed there again, gets its marker only at that pair's own place in source order, also when the `rebuild_complete` is written after it, which then has no marker before it.

- A restart of the owner's process with the streams kept: neither stream nor `envoy_fanout` is restored or replaced, and there is no takeover.
  A restart is an activation, as each activation of fan-out is: it takes a new term, above the owner key's and every fence's, writes the owner key with that term at a new revision, installs a copy fence and a mailbox fence of that term, and retires the process it replaces.
  The restarted process knows no position beyond its checkpoint, so its position and its context and follow state return to the checkpoint's, it handles again each source it had passed after the checkpoint, and the mailbox stream drops each copy whose id its duplicate window holds, an unexpired one, so only a copy that expired is stored again.
  A restore after the restart rebuilds up to the checkpoint, the source the restarted owner had reached, and normal copying after `rebuild_complete` handles the sources after it, so no copy between the checkpoint and the position reached before the restart is lost.

- A forced stop after a restore returns a stream or `envoy_fanout` to a point before the owner's activation.
  ENVOY_MAILBOXES holds the mailbox fence history, and its kept prefix determines the newest fence at or below the restore point, or none.
  ENVOY_NOTIFICATIONS holds the copy fence history in the same way, and `envoy_fanout` the owner key's writes and each checkpoint's revision, so a restore of `envoy_fanout` puts back the newest owner key at or below the restored checkpoint's revision.
  The process remembers the mailbox fence and the owner-key revision its writes expect.
  If a restore puts back an older mailbox fence, an older copy fence or an older owner key, the owner stops at the restore and stores none of its markers.
  With no process active or acquiring, `restartOwner` then takes a term above every fence, recovers its checkpoint, writes the restore's markers at once only to the contexts its checkpoint registers, and rebuilds up to the checkpoint.
  Normal copying handles every source above it again, registrations included.
  N gets its registration marker again at its own place, above `restored_through`, also where the restore kept the marker an owner had stored before it committed that source; that marker activates N, and N's `stream_replaced` marker comes right after it.
  N's first read under the new identity reports a `stream_replaced` gap, voids its old watermark and position, and starts at the new stream's first copy.

- Activation after a restore of ENVOY_MAILBOXES: under the new identity, a context's activation point is the first marker of its pair in force stored above `restored_through`, and never a `rebuild_complete`.
  A marker at or below `restored_through` and a marker of another pair activate nothing, so a context reads its merged view, and the copies the other mailboxes of its session kept, until its pair's marker comes; a context that is not activated takes a second marker of its own pair as nothing.
  An activated context that reads another marker of its own pair above its activation point starts its view again, after a tail check: it takes the pair that the check names and the answer's recomputed first watermark (`firstWatermark`), none where the `mailbox_stream_id` changed since the registration, `read_seq` 0, keeps `mailbox_seq`, and activates only at a marker above both `restored_through` and that kept `mailbox_seq` (`floor`).
  A marker of another pair whose tail check names another pair than the context's does the same with that pair, and so does a start that finds one: the scope change, where the source landed N's lost registration again before N started.
  A context that registers again above the boundary has a new pair, so the marker the rebuild writes for the pair it had at the boundary activates nothing, and it activates at its new registration's marker, after each sibling copy that its merged view must read.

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
| `move` | O on A; N registers on A and B | two A or B messages, N's registration, O's retirement, one tick, one expiry |
| `restore` | O on A, after it handled two direct messages | one direct or B message, N's registration on A and B, one restore of both streams or of `envoy_fanout`, one tick, one expiry |
| `notificationsRestore` | O on A, after it handled two direct messages | one direct or B message, N's registration on A and B, one restore of ENVOY_NOTIFICATIONS alone, after which the library may register N again before the source lands N's lost records, one tick, one expiry |
| `restartRestore` | O on A, after it handled two direct messages | one direct or B message, N's registration on A and B, one restart of the owner's process, then one restore of both streams, one tick, one expiry |
| `restartFanoutRestore` | O on A, after it handled two direct messages | one direct or B message, N's registration on A and B, one restart of the owner's process, then one restore of `envoy_fanout`, one tick, one expiry |
| `authority` | R on the repository topic G | two G messages, one clock tick, one optional pass |
| `absence` | O on A | two A messages, one absence, one tick, one expiry, one absence retirement |

The two restart profiles restart the owner's process only where it had passed a source after its checkpoint, between a copy step and its commit, because anywhere else a restart leaves the process's position and state as they were.
Each takes its restore only after the restart.

The scenario tests (`run ...Test`) each walk one path of a profile, most of them a path that a planted fault breaks.

## Rows

The manifest has forty-three delivery-promise descriptors: thirty-one descendants of nineteen continuing formal-model targets, two returning-registration parent profiles and ten exhaustive proof pieces.
The nineteen continuing targets keep their original five-minute outer limits; seven run their complete descendant families through one bounded checker-worker pool, and twelve retain one descriptor each.
`delivery-promise` checks the profiles with no restore and keeps the scenario tests and Go replay checks.
The returning-registration checks use small, short targets with a 60-second outer limit, selected by stage and property rather than new medium test exceptions.
Each restore descriptor names a split profile in `SPLITS`.
A split runs as its base profile, but publishes only one of its messages, takes only one form of its restore, takes its restore only before or only after N's registration, publication or the clock's tick, or takes a restore of both streams only with the snapshots it names.
Those are a snapshot of ENVOY_MAILBOXES that keeps the owner's mailbox fence in force, or one that puts an older fence back; a snapshot of ENVOY_NOTIFICATIONS that keeps the restart's copy fence, the newest one, or one that loses it; and a snapshot of ENVOY_MAILBOXES that keeps a number of messages, the restore's `k`, in a given range.
The direct registered `restoreStreams` rows and the direct registered `restartRestore` rows that put an older mailbox fence back but keep the restart's copy fence split by `k`: none (`-k0`), one (`-k1`), two (`-k2`), or three or more (`-k3-up`) mailbox items kept.
The corresponding B-message `restartRestore` rows split into none and one or more.
A base profile allows one message, one restore and one registration of N, and each of them, and the snapshots of each restore, are divided among its splits, so its splits' runs together are its runs, but for `restoreStreamsAgain`.
That split of `restore` publishes an A message, which its base does not, restores both streams after N's registration, registers N first on B alone, and lets the library register N again on A and B after the restore (`registerAgain`); the scope change subscribes N only after that, since it only widens scope.
So its runs hold the history of a context registered before the boundary that registers again above it, after a sibling's copy on its new topic.
Its two tick parent profiles keep all fourteen simulation properties and their four assigned faults.
Their exhaustive pieces split by `k = 0`, `k = 1`, `k = 2` and `k >= 3`; the tick-unspent `k = 0` and `k = 2` pieces each split again by publication timing at restore.
Each piece keeps all eleven hold properties, with the parent's transitions and event budgets.
Every restoring history belongs to exactly one piece; histories with no restore belong to every piece of that tick parent.
The parents retain every witness and fault assignment, so the exhaustive partition removes no witness or planted-fault obligation.
The registration split tests `allowed("register")` at the restore: the unregistered half requires it and the registered half requires its negation.
A history that restores without ever registering N belongs to the unregistered half.
Histories with no restore are common to both halves.
The tick splits require `allowed("tick")` or its negation at the restore; neither disables the tick before or after the restore in the other histories.
The two guards cover every event order, but event orders on opposite sides can reach shared states, so their union is a history partition rather than a disjoint state partition.
For registration and retained-prefix splits, count the shared no-restore states once: the whole count equals the sum of the piece counts minus one no-restore count for each additional piece.
The tick-unspent `k = 0` and `k = 2` publication pieces require `allowed("publish")` or its negation only at the restore.
Publication can still follow the restore in the unspent piece, and no-restore histories belong to both pieces of a pair.
The restore budget is one and is never replenished, so every original restoring history belongs to one publication piece after renaming its profile.
This covers histories, not disjoint state counts: paths can share or converge on states.
Each other row has one entry file named for its module in snake case, such as [`restore_streams_again_tick_unspent_k0_publish_unspent_row.qnt`](restore_streams_again_tick_unspent_k0_publish_unspent_row.qnt).
Each entry imports `promise.* from "./delivery_promise"` and no other row.
Quint 0.35 flattens every module loaded from an entry and its imports before selecting `--main`, so separate entries keep unrelated proof rows and scenario tests out of that work.
Rows import `promise` directly because the TLA+ compiler cannot flatten a named import of `deliveryPromise`.

State-only `val` definitions use Quint's per-state evaluator cache.
They read only unprimed variables, which stay unchanged while an action tries alternatives; advancing the state clears the cache.
The source-order property checks each later item's repeat status before comparing its earlier items, so a mailbox scan is not repeated for every ordered pair.
Each visibility traversal binds the current-state `activated(c)` once and shares it across candidate positions.
Own-mailbox candidates are admitted before that value is needed; the fold still selects the minimum visible sequence, and the expiry traversal returns the same set of source sequences.

### Continuing target families

Every identifier in this table has the prefix `delivery-promise-`.
The public targets below check all listed descriptors within one original outer deadline; every other continuing target retains its descriptor.

| Continuing target suffix | Descriptor suffixes |
| --- | --- |
| `restore-streams-direct-registered` | `restore-streams-direct-registered-k0`, `restore-streams-direct-registered-k1`, `restore-streams-direct-registered-k2`, `restore-streams-direct-registered-k3-up` |
| `restore-streams-topic` | `restore-streams-topic-unregistered`, `restore-streams-topic-registered` |
| `notifications-restore-direct` | `notifications-restore-direct-unregistered`, `notifications-restore-direct-registered-tick-unspent`, `notifications-restore-direct-registered-tick-spent` |
| `notifications-restore-topic` | `notifications-restore-topic-unregistered`, `notifications-restore-topic-registered-tick-unspent`, `notifications-restore-topic-registered-tick-spent` |
| `restart-restore-direct-kept` | `restart-restore-direct-kept-unregistered`, `restart-restore-direct-kept-registered` |
| `restart-restore-direct-older-registered-copy-kept-k2-up` | `restart-restore-direct-older-registered-copy-kept-k2`, `restart-restore-direct-older-registered-copy-kept-k3-up` |
| `restart-fanout-restore-direct` | `restart-fanout-restore-direct-unregistered`, `restart-fanout-restore-direct-registered-tick-unspent`, `restart-fanout-restore-direct-registered-tick-spent` |

### Descriptor properties and faults


| Row | Module | Profile | Witnesses | Planted faults |
| --- | --- | --- | --- | --- |
| `delivery-promise` | `deliveryPromise` | `window`, `takeover`, `move`, `authority`, `absence` | `deliveredSeen`, `retentionGapSeen`, `contextRetiredGapSeen`, `repositoryWithheldGapSeen`, `quietFollowAfterTakeoverSeen`, `mergedViewSeen` | the first eight of the table below, `watermark-of-registration-alone` and `mailbox-seq-lowered-by-old-copy` |
| `delivery-promise-restore-streams-direct-unregistered` | `restoreStreamsDirectUnregisteredRow` | `restoreStreamsDirectUnregistered` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `floor-under-old-stream-id`, `rebuild-from-newer-checkpoint`, `rebuild-stores-held-copy` |
| `delivery-promise-restore-streams-direct-registered-k0` | `restoreStreamsDirectRegisteredK0Row` | `restoreStreamsDirectRegisteredK0` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `rebuild-from-newer-checkpoint`, `rebuild-skips-standing-marker`, `mailbox-seq-lowered-by-old-copy` |
| `delivery-promise-restore-streams-direct-registered-k1` | `restoreStreamsDirectRegisteredK1Row` | `restoreStreamsDirectRegisteredK1` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `rebuild-from-newer-checkpoint`, `rebuild-stores-held-copy`, `rebuild-skips-standing-marker`, `mailbox-seq-lowered-by-old-copy` |
| `delivery-promise-restore-streams-direct-registered-k2` | `restoreStreamsDirectRegisteredK2Row` | `restoreStreamsDirectRegisteredK2` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `rebuild-from-newer-checkpoint`, `rebuild-stores-held-copy` |
| `delivery-promise-restore-streams-direct-registered-k3-up` | `restoreStreamsDirectRegisteredK3UpRow` (`restoreStreamsDirectRegisteredK3UpTemporal` for `recoverySettles`) | `restoreStreamsDirectRegisteredK3Up` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen`, `restoredNSettled` | `activation-at-kept-marker`, `rebuild-skips-standing-marker`, `mailbox-seq-lowered-by-old-copy` |
| `delivery-promise-restore-streams-topic-unregistered` | `restoreStreamsTopicUnregisteredRow` | `restoreStreamsTopicUnregistered` | `deliveredSeen`, `retentionGapSeen` | none |
| `delivery-promise-restore-streams-topic-registered` | `restoreStreamsTopicRegisteredRow` | `restoreStreamsTopicRegistered` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `rebuild-from-newer-checkpoint`, `rebuild-stores-held-copy`, `rebuild-skips-standing-marker` |
| `delivery-promise-restore-fanout` | `restoreFanoutRow` | `restoreFanout` | `deliveredSeen`, `retentionGapSeen` | `fanout-rebuild-from-newer-position`, `rebuild-stores-held-copy`, `rebuild-skips-standing-marker`, `mailbox-seq-lowered-by-old-copy` |
| `delivery-promise-notifications-restore-direct-unregistered` | `notificationsRestoreDirectUnregisteredRow` | `notificationsRestoreDirectUnregistered` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `rebuild-stores-held-copy`, `mailbox-seq-lowered-by-old-copy` |
| `delivery-promise-notifications-restore-direct-registered-tick-unspent` | `notificationsRestoreDirectRegisteredTickUnspentRow` | `notificationsRestoreDirectRegisteredTickUnspent` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `rebuild-stores-held-copy` |
| `delivery-promise-notifications-restore-direct-registered-tick-spent` | `notificationsRestoreDirectRegisteredTickSpentRow` | `notificationsRestoreDirectRegisteredTickSpent` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `rebuild-skips-standing-marker` |
| `delivery-promise-notifications-restore-topic-unregistered` | `notificationsRestoreTopicUnregisteredRow` | `notificationsRestoreTopicUnregistered` | `deliveredSeen`, `retentionGapSeen` | `rebuild-stores-held-copy` |
| `delivery-promise-notifications-restore-topic-registered-tick-unspent` | `notificationsRestoreTopicRegisteredTickUnspentRow` | `notificationsRestoreTopicRegisteredTickUnspent` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `marks-only-applied-contexts`, `affected-by-landing-position`, `affected-by-replacing-registration` |
| `delivery-promise-notifications-restore-topic-registered-tick-spent` | `notificationsRestoreTopicRegisteredTickSpentRow` | `notificationsRestoreTopicRegisteredTickSpent` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `registration-not-landed-again`, `rebuild-stores-held-copy` |
| `delivery-promise-restart-restore-direct-kept-unregistered` | `restartRestoreDirectKeptUnregisteredRow` | `restartRestoreDirectKeptUnregistered` | `deliveredSeen`, `retentionGapSeen` | `restart-keeps-old-term`, `rebuild-stores-held-copy` |
| `delivery-promise-restart-restore-direct-kept-registered` | `restartRestoreDirectKeptRegisteredRow` | `restartRestoreDirectKeptRegistered` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `restart-keeps-old-term`, `rebuild-stores-held-copy`, `rebuild-skips-standing-marker` |
| `delivery-promise-restart-restore-direct-older-unregistered` | `restartRestoreDirectOlderUnregisteredRow` | `restartRestoreDirectOlderUnregistered` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `forced-restart-keeps-pre-stop-position`, `rebuild-stores-held-copy` |
| `delivery-promise-restart-restore-direct-older-registered-copy-lost` | `restartRestoreDirectOlderRegisteredCopyLostRow` | `restartRestoreDirectOlderRegisteredCopyLost` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `rebuild-stores-held-copy`, `rebuild-skips-standing-marker` |
| `delivery-promise-restart-restore-direct-older-registered-copy-kept-k0` | `restartRestoreDirectOlderRegisteredCopyKeptK0Row` | `restartRestoreDirectOlderRegisteredCopyKeptK0` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `forced-restart-keeps-pre-stop-position` |
| `delivery-promise-restart-restore-direct-older-registered-copy-kept-k1` | `restartRestoreDirectOlderRegisteredCopyKeptK1Row` | `restartRestoreDirectOlderRegisteredCopyKeptK1` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `forced-restart-keeps-pre-stop-position`, `rebuild-stores-held-copy` |
| `delivery-promise-restart-restore-direct-older-registered-copy-kept-k2` | `restartRestoreDirectOlderRegisteredCopyKeptK2Row` | `restartRestoreDirectOlderRegisteredCopyKeptK2` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `forced-restart-keeps-pre-stop-position` |
| `delivery-promise-restart-restore-direct-older-registered-copy-kept-k3-up` | `restartRestoreDirectOlderRegisteredCopyKeptK3UpRow` | `restartRestoreDirectOlderRegisteredCopyKeptK3Up` | `deliveredSeen`, `retentionGapSeen` | `rebuild-stores-held-copy`, `rebuild-skips-standing-marker` |
| `delivery-promise-restart-restore-topic-kept` | `restartRestoreTopicKeptRow` | `restartRestoreTopicKept` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `restart-keeps-old-term`, `rebuild-stores-held-copy`, `rebuild-skips-standing-marker` |
| `delivery-promise-restart-restore-topic-older-copy-lost` | `restartRestoreTopicOlderCopyLostRow` | `restartRestoreTopicOlderCopyLost` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `rebuild-stores-held-copy`, `rebuild-skips-standing-marker` |
| `delivery-promise-restart-restore-topic-older-copy-kept-k0` | `restartRestoreTopicOlderCopyKeptK0Row` | `restartRestoreTopicOlderCopyKeptK0` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `forced-restart-keeps-pre-stop-position` |
| `delivery-promise-restart-restore-topic-older-copy-kept-k1-up` | `restartRestoreTopicOlderCopyKeptK1UpRow` | `restartRestoreTopicOlderCopyKeptK1Up` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `forced-restart-keeps-pre-stop-position`, `rebuild-stores-held-copy`, `rebuild-skips-standing-marker` |
| `delivery-promise-restart-fanout-restore-direct-unregistered` | `restartFanoutRestoreDirectUnregisteredRow` | `restartFanoutRestoreDirectUnregistered` | `deliveredSeen`, `retentionGapSeen` | `restart-keeps-pre-restart-position` |
| `delivery-promise-restart-fanout-restore-direct-registered-tick-unspent` | `restartFanoutRestoreDirectRegisteredTickUnspentRow` | `restartFanoutRestoreDirectRegisteredTickUnspent` | `deliveredSeen`, `retentionGapSeen` | `restart-keeps-pre-restart-position` |
| `delivery-promise-restart-fanout-restore-direct-registered-tick-spent` | `restartFanoutRestoreDirectRegisteredTickSpentRow` | `restartFanoutRestoreDirectRegisteredTickSpent` | `deliveredSeen`, `retentionGapSeen` | `rebuild-stores-held-copy` |
| `delivery-promise-restart-fanout-restore-topic` | `restartFanoutRestoreTopicRow` | `restartFanoutRestoreTopic` | `deliveredSeen`, `retentionGapSeen` | `restart-keeps-pre-restart-position`, `rebuild-stores-held-copy` |
| `delivery-promise-restore-streams-again-tick-unspent` | `restoreStreamsAgainTickUnspentRow` | `restoreStreamsAgainTickUnspent` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `rebuild-stores-held-copy`, `rebuild-skips-standing-marker`, `rebuild-marker-of-pair-at-completion` |
| `delivery-promise-restore-streams-again-tick-spent` | `restoreStreamsAgainTickSpentRow` | `restoreStreamsAgainTickSpent` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `rebuild-from-newer-checkpoint` |

The ten exhaustive returning-registration descriptors check all eleven holds in small targets, with typechecking.
They retain `delivery-promise-restore-streams-again-tick-{unspent,spent}-k{0,1,2,3-up}`, except that tick-unspent `k0` and `k2` each have the two suffixes `-publish-unspent` and `-publish-spent` instead.
The two unsuffixed tick parents run typechecking and all fourteen simulation properties, one property per small target; each selected property's assigned faults run with it.
Their scenario list is empty; the existing `registeredAgainAboveBoundaryTest` remains in `delivery-promise`.

Each split family's pieces together retain every planted fault of that family; the row table assigns each fault to a piece that holds its counterexample without repeating its checker in every piece.
Each continuing family's descendants keep their full typecheck, simulation, exhaustive and selected fault stages within the family's original five-minute outer limit.
TLC finds no counterexample of `floor-under-old-stream-id` in the `delivery-promise-restore-streams-direct-registered-*` rows, and none of `activation-at-kept-marker` in `delivery-promise-restore-streams-direct-unregistered`, `-k0`, `-k1` or `-k2`: N's registration marker is at least item 3, so only `-k3-up` can keep it.
`floor-under-old-stream-id` breaks N's reading of a copy in O's mailbox, and O, on topic A, gets no copy of a B message, so that fault is not listed in the `delivery-promise-restore-streams-topic-*` rows.
Those topic rows do not check `recoverySettles`, so they carry no `activation-at-kept-marker` assignment.
`delivery-promise-restore-streams-again-tick-spent` carries no `activation-at-kept-marker` assignment because the unchanged patch preserves all six stored variables, enabled transitions and original outcomes in that row.
The four faults of a restore of ENVOY_NOTIFICATIONS each lose a B message that only N accepts, so the two `delivery-promise-notifications-restore-topic-registered-*` pieces together list them.
`forced-restart-keeps-pre-stop-position` changes the forced restart, which in the `older` rows follows a restore that puts an older mailbox fence back; the `ci` simulation finds no counterexample of it in the `kept` rows, where it follows only a restore that loses the restart's copy fence, nor in the two `copy-lost` rows, so they do not list it.
It also breaks the forced restart after a restore of `envoy_fanout` that puts an older owner key back, in the `restart-fanout-restore` rows, which belong to another base profile.
`restart-keeps-old-term` lets the owner store after a restore only where the restore keeps the restart's mailbox fence, so only the `kept` rows list it: in the `older` rows the restore stops the owner, and the forced restart activates it again.
`fanout-rebuild-from-newer-position` changes the restore of `envoy_fanout`, which only `delivery-promise-restore-fanout` takes.
`rebuild-stores-held-copy` changes the re-handle phase of the rebuild.
The `-k0` rows keep no mailbox message, and in `delivery-promise-restart-fanout-restore-direct-unregistered` every restore rolls back to an earlier owner key whose forced restart rebuilds no source before `rebuild_complete`, so those rows do not list it.
Other split families assign it to one piece as the row table shows.
`rebuild-skips-standing-marker` breaks every rebuild that finds a marker of N's pair standing, so every split row whose restore can follow fan-out's copy of N's registration holds its counterexample; the rows that list it cover each form of restore, and the others leave it out to keep their CI time.
`rebuild-marker-of-pair-at-completion` needs a registration again above the boundary, which only the `delivery-promise-restore-streams-again-*` pieces take; their restore comes after N's registration, as in the direct-registered split rows, so they do not list `floor-under-old-stream-id` either.
`mailbox-seq-lowered-by-old-copy` breaks every read from 0 that meets a context's own copies again: a registration again after a retirement in `absence`, and a view that starts again at a second marker of its pair after any restore; the rows that list it cover `absence` and each form of restore, and the others leave it out to keep their CI time.

Every descriptor checks the eleven safety hold properties; `delivery-promise-restore-streams-direct-registered-k3-up` also checks the temporal progress hold `recoverySettles` through its companion module `restoreStreamsDirectRegisteredK3UpTemporal` (with unconditional stuttering) and the witness `restoredNSettled`, and `delivery-promise` also runs `tracesDecode`, `clientMachineFollows` and the scenario tests.
Every split row except the ten exhaustive-only returning-registration pieces declares `deliveredSeen` and `retentionGapSeen`.
A restore of `envoy_fanout` loses no record, and a B message published before N registers is not eligible, so those rows, `delivery-promise-notifications-restore-topic-unregistered` and `delivery-promise-restore-streams-topic-unregistered` reach no `store_loss` gap.
In `delivery-promise-restart-restore-direct-kept-unregistered`, the optional restart requires the direct message's copy to be stored first, and the kept mailbox fence requires that copy to survive the restore, so it also reaches no `store_loss` gap.
In `delivery-promise-restart-restore-direct-older-registered-copy-kept-k3-up`, restoring an older mailbox fence while keeping at least three mailbox items requires both the optional publication and N's registration before the restart.
Keeping that restart's copy fence then retains all four source records, so no source is lost even when mailbox copies are lost and rebuilt.
Its `-k2` sibling retains the split family's `storeLossGapSeen` witness.
Every other split row except those ten pieces and `delivery-promise-restart-restore-direct-older-registered-copy-kept-k3-up` also declares `storeLossGapSeen`.

## Properties

Each property except `recoverySettles` and the two Go checks is a non-temporal invariant or observation with no `stage`, so `simulate` samples it and TLC decides it; `recoverySettles` is a temporal hold checked by TLC in `exhaustive`.

| Property | Kind | What it checks |
| --- | --- | --- |
| `deliveredOrGap` | hold | Once every session is quiescent, each eligible message is delivered or has an explicit gap: `retention`, `store_loss`, `context_retired` or `repository_withheld`. |
| `othersUndelayed` | hold | A session's promise holds once fan-out and that session's own clients are quiescent, whatever another session's full or stalled window does. |
| `windowNoLoss` | hold | No context's `mailbox_seq` passes a copy of its own mailbox that its session neither handled nor has a gap for. |
| `quietFollowApplies` | hold | Each process that believes it is active holds every follow record below its position, so an accepted quiet follow applies after takeover. |
| `formerOwnerRefused` | hold | The checkpoint stored after the owner key's last write is the owner's, each fan-out write in either stream carries the term of the fence in force where it landed, and each stream's fences rise, each fence's term above the one before it. |
| `ackAfterDurable` | hold | The acknowledged sources are at or below the newest checkpoint stored, which a restore of `envoy_fanout` can return to an older one, and their copy steps completed. |
| `sourceOrder` | hold | Each session's copies and source markers appear in its mailboxes in source order, apart from repeats: a copy fan-out stores again once an earlier one expired, and a registration marker stored again, at its own place or at the rebuild's end. |
| `copiesOnce` | hold | No mailbox holds two unexpired messages of one kind for one source, but for registration markers: one at the registration's own place, one more there across `restored_through`, and one at the rebuild's end, each place having an id of its own. The mailbox stream drops a write whose id its duplicate window holds, across a restore too, so fan-out stores again only a copy that expired and those markers. |
| `rolledBackOwnerStoresNothing` | hold | An owner that activated, by takeover or by a restart, after the point to which a restore returns `envoy_fanout` or ENVOY_NOTIFICATIONS stores no copy or marker from that restore on until it activates again. |
| `markerBeforeCompletion` | hold | Each `rebuild_complete` in a registered context's mailbox has right before it, after the rebuild's last rebuilt copy, the marker of the pair that the registration in force at the restore boundary resolved to, except where that registration never resolved, or resolved to a pair above the boundary, whose marker comes only at its own place. The rebuild's boundary is `rebuiltTo`, which fan-out's state keeps for this property alone. |
| `mailboxSeqKept` | hold | A context's `mailbox_seq` never goes back under one `mailbox_stream_id`: it stays at or above the `mailbox_seq` that its last start of a read from 0 kept (`floor`). Within a read a client reads its mailboxes in order, so only such a read meets its own copies below its `mailbox_seq` again: a view that starts again under the pair rule, or a registration again after its context retired. |
| `recoverySettles` | hold, temporal | Under `fairDelivery` and unconditional stuttering, every execution of `delivery-promise-restore-streams-direct-registered-k3-up` eventually remains `settled`. |
| `restoredNSettled` | witness | A settled state after a mailbox restore (`mailbox.sid > 1`), with N up under the current mailbox identity and a registration marker of its current pair retained at or below `restored_through`. |
| `deliveredSeen` and the four `...GapSeen` | witness | A settled state with a delivered message, or with a gap of each kind. |
| `quietFollowAfterTakeoverSeen` | witness | The new owner copied a message that only the quiet follow admits, and s1 holds it. |
| `mergedViewSeen` | witness | N delivered, through its merged view, a copy only O's mailbox holds and O never handled. |
| `tracesDecode` | hold, Go | [`TestEachOutcomeTraceDecodes`](../../../packages/envoy/modelreplay/deliverypromise/trace_test.go) generates one ITF trace of each outcome, one of `restartRestore` and one of its forced-restart path, and decodes each through `modelreplay`'s reader. |
| `clientMachineFollows` | hold, Go | The `TestTheClientMachineFollowsTheDeliveryPromiseModel<Module>` tests of [`replay_test.go`](../../../packages/envoy/modelreplay/nativeclient/replay_test.go), one per trace module, replay twelve traces of their module against `nativeclient`'s client state machine and compare, after each step, each context's client record and the sessions' `fate` with the machine's. |

## Assumptions

Fairness: the fan-out processes' copy, commit and acquisition steps, the owner's forced restart once it stopped and no process is active or acquiring, the rebuild after a restore, a pass while a repository source waits for one, and each client's reads, live frames, heartbeat, reconnection, recovery from a stalled handler and the library's completion of a change of scope are weakly fair.
Publishing, frame loss, stalls, absence, takeover, optional process restart, restore, expiry, the clock, the absence retirement, N's registration (`registerN`), O's retirement by the library (`retireO`) and passes no source waits for are not.
A run is quiescent where no fair action is enabled, and `deliveredOrGap` and `othersUndelayed` check the promise there, so each is an invariant that stands for the promise under that fairness.
`settled` and `quiescentFor` read the guards the fair actions use, so a fault that changes a guard changes quiescence with it.
`fairDelivery` transcribes this exact action-level weak fairness (including `readNext`'s restart branch, `forcedRestart` only while `fencedOut`, and `requiredPass` only while `passRequired`) for `recoverySettles` without requiring optional events, exhausted budgets, activation or successful read completion.

Retention: one tick of the clock stands for the mailbox retention, and every profile with a change of scope or a restore, as `absence`, takes one tick and one expiry.
A copy stored before the last tick may expire.
A read spans no tick, standing for the margins D and 2S of the watermark rule, and a read whose watermark is older than the clock reports a `retention` gap that covers each expired copy it passes.
A read ends at the newest retained item in the mailboxes selected when it started, including items that its view excludes, and never below its start.
Before activation it selects every mailbox of the session; after activation it selects the context's own mailbox.
The client's `whole` records that selection until the read ends, even when the read activates the context partway through.
Passing a no-host marker of the context's own mailbox before activation advances `read_seq` and leaves `mailbox_seq` unchanged.
The activation marker itself sets activation and advances `mailbox_seq`, post-activation own-mailbox accounting advances `mailbox_seq`, and a host-handled own copy or gap advances `mailbox_seq` in either state; sibling items never advance `mailbox_seq`.
A tail check uses the mailboxes that the next read would select and returns their newest retained item, or 0.
`regAt` holds only the registration descriptor's original captured clock epoch.
Each registration resolution, including an unchanged-pair tail answer, combines that epoch with the context's usable own durable position and the current acknowledged positions of qualifying earlier registrations (`watermarkFrom`).
A same-identity own position with an accounted epoch participates even when the notification stream lost its earlier registration record.
Without a usable own position, an earlier own registration voids the answer; a first registration, including a re-landed copy of that same registration identity, needs no own position.
Sibling qualification follows registration identity order or a retained context record below the resolved pair.
The combination takes the oldest epoch and becomes void if any qualifying position has no watermark under the capture's mailbox identity.
`accAt` represents the acknowledged durable position, not a pending write: registration, a read's end, a view's restart, and a mailbox-identity change each include that position's acknowledgement in their model step.
Handling an individual frame leaves `accAt` unchanged, so there is no separate volatile watermark in this abstraction.
An unchanged-pair start keeps its position's existing `accAt`; a changed-pair start and a second own marker take the answer's recomputed combination.
An ordinary same-pair, same-identity heartbeat preserves `read_seq`, activation and advanced accounting; a recomputed service answer alone does not reset the client.
The capture's mailbox identity is `client.sid` until `readNext` adopts a new identity, which voids `regAt` and `accAt` to -1 in that same step.
`restoreNotifications`, `startN` and `startAgain` never replace `sid`; `registerN` and `reregistered` write a new capture and identity together.
A newly acknowledged registration captures its own epoch and combines it with the current earlier durable positions, even when it replaces a lost registration.
Only the epochs that freshness and expiry read are kept: a repository source's and a pass record's, and a copy's; every other record and every marker carries epoch 0.

Message ids: a copy's id is its mailbox, its kind and its source, and the mailbox stream drops a write whose id its duplicate window holds, an unexpired message of the same mailbox, kind and source; normal copying and the rebuild after a restore follow this one rule, so each stores again a copy that expired, which the window no longer holds.
The duplicate window holds across a restore through a snapshot (`TestTheDuplicateWindowHoldsAcrossASnapshotRestore` in [`packages/envoy/internal/testnats`](../../../packages/envoy/internal/testnats/duplicate_window_test.go) pins it on three replicas of nats-server 2.15.4), so the rebuild after a restore also drops a copy that the stream holds unexpired, and stores again only a copy that the restore lost, or one that expired.
A registration marker's id takes in the mailbox identity's recovery: after a restore of ENVOY_MAILBOXES the rebuild stores again, above `restored_through`, a marker that the restore kept, and after a restore that keeps the identity the stream drops the marker's second store.
The marker the rebuild writes before a `rebuild_complete` has an id of its own, so it and the `rebuild_complete` are always new messages.
Each session's digest record is keyed by the source, so a copy handled through another mailbox, or a copy that expired and that fan-out stored again, is a repeat.
The records fan-out stores carry no message id; the fences condition them instead.

Repository authority: an epoch of the clock is the 60 seconds of the freshness rule, so a pass in the source's epoch before it was stored at most 60 seconds before the source.
The set in force maps the repository to project P, which R's scope sees.

## What it leaves out

The model has one partition, one repository, two sessions and three contexts, and no role mailboxes.
The context-records bucket keeps every context record.
A restore of both streams loses only message records of ENVOY_NOTIFICATIONS, never a registration, follow or retirement record.
A restore of ENVOY_NOTIFICATIONS alone may lose the stream's copy of a context record, and the source lands each lost one again in the restore's own step, above every lost record, or N's replacing registration alone where the library registered N again first; the restore profiles hold only registration records.
Revisions keep each comparison fan-out makes, not NATS's count of KV writes: an owner-key write takes the next odd revision, and a checkpoint the last owner-key write's revision + 1.
So the commit's compare-and-set (the owner key's revision against the process's), a checkpoint's revision against the owner key's, the owner key a restore of `envoy_fanout` puts back (the newest owner-key write at or below the restored checkpoint's revision) and an activation's revision against the restored checkpoint's keep their truth values, while the checkpoints between two owner-key writes share a revision, which no rule compares, and no state records how many checkpoints came before a write.
A restore of `envoy_fanout` returns the checkpoint, the context and follow state and the owner key of its snapshot, but not the revision of the newest owner-key write, so no owner-key write after it takes a revision an earlier one took.
Mailbox fence publications are represented at boundaries between mailbox items, without consuming the item sequence numbers used by the clients.
An empty fence history means no fence; the profiles start with a mailbox fence at boundary 0 and a copy fence before the first record.
A restore and the live owner's next write attempt are one transition: the owner stops there when the restore put back an older fence or owner key, and otherwise stores the restore's markers.
The model keeps the checkpoint recovery and marker recipients, but leaves out restart timing, retries and the process supervisor.
An identity-change gap is counted in the client's `streamGaps`, and its `store_loss` entries in `fate` name the messages it covers.
A `stream_replaced` gap names the messages it covers, which the model computes from the lost records themselves; fan-out and the library read none of them, and the gap's interval, from `restored_through` + 1, stands for them.
After the source lands a lost registration record again, the registration's resolved pair is the record's new position.
Normal copying, as the rebuild does, drops a copy whose id the duplicate window holds, also after a restore, and stores again a copy that expired; a marker never expires.
The library registers N a second time only in the `restoreStreamsAgain` profile, its two tick parents and their retained-prefix pieces, after the restore and before the scope change subscribes N, so a registration again never meets a subscribed context; the tail check before a view's restart is answered in the step that reads the marker.
A takeover in the middle of a rebuild is out of reach: no restore profile takes a takeover, and a restore that stops the owner does so before its rebuild, so one owner stores each rebuild's markers.
No source expires before fan-out copies it.
Moves only widen scope, and no context unfollows.
It leaves out the 24-hour context rewrite, fence refresh, liveness outside the bounded `recoverySettles` check of `delivery-promise-restore-streams-direct-registered-k3-up`, AckWait and outstanding pulls, the catch-up service's admission queue and context cap, dead letters, the `outcome` and `repeats` fields and the crash of a host handler between its effect and its receipt.
The authority writer's change records and repositories that share a key are not modelled.
Each profile takes its own environment events, so the model does not combine, for example, a takeover with a restore, and each run takes at most one restore and so one rebuild.
A registration pair that moves away and comes back takes two restores, so no run here holds it.
`TestEveryHistoryOfRestoresGivesTheHostEachCopyAndActivatesTheContext` in `packages/envoy/nativeclient` walks those histories on the client library itself.

## Planted faults

Each patch under [`faults/`](faults/) that the manifest names applies with `-p1` and gives a counterexample of the property the manifest names, in the row that lists it (see [Rows](#rows)); the two at the end of this section fail a scenario test instead.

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
| `activation-at-kept-marker` | `recoverySettles` | After a restore of ENVOY_MAILBOXES, a context activates at its registration marker that the restore kept, at or below `restored_through`; encountering a later marker of its own pair restarts its view from 0 and repeats that cycle under `fairDelivery` without settling. |
| `restart-keeps-pre-restart-position` | `deliveredOrGap` | After a restart, the new term's process starts at the position the old one had reached before the restart with the checkpoint's context state, so it skips the sources between its checkpoint and that position, and a registration it had applied there is lost. |
| `forced-restart-keeps-pre-stop-position` | `deliveredOrGap` | After a restore stops the owner, the forced restart resumes at the pre-stop position rather than the checkpoint, so a source above the checkpoint whose copies were lost is skipped. |
| `restart-keeps-old-term` | `rolledBackOwnerStoresNothing` | A restart takes the owner's term again rather than a term above every fence. A restore that keeps the restart's mailbox fence and returns ENVOY_NOTIFICATIONS to before the restart then leaves a copy fence of the owner's term in force, so the owner goes on storing markers. Its counterexample is the path of `restoredCopyFenceTest`. |
| `marks-only-applied-contexts` | `deliveredOrGap` | After a restore of ENVOY_NOTIFICATIONS, fan-out stores `stream_replaced` markers only for the contexts it had applied, so a context whose registration committed before the restore and that fan-out applies after it gets no marker. Its counterexample is the path of `notificationsOnlyPathTest`: the restore loses a B message that only N accepts, before fan-out applies N's registration, and B gets no gap. |
| `affected-by-landing-position` | `deliveredOrGap` | Fan-out judges a context affected by the position its registration record lands at rather than by whether its head held a value at the restore, so a registration whose record a restore of ENVOY_NOTIFICATIONS alone lost, and the source landed again above `restored_through`, gets no marker. |
| `registration-not-landed-again` | `deliveredOrGap` | After a restore of ENVOY_NOTIFICATIONS alone, the source does not land a lost context record again, so fan-out never applies a registration committed before the restore and copies nothing to its context. |
| `affected-by-replacing-registration` | `deliveredOrGap` | Fan-out judges a context affected by the revision of the registration it applies rather than by whether its head held a value at the restore. Its counterexample is the path of `replacedRegistrationTest`: the restore loses N's registration and a B message that only N accepts, the library registers N again before the source lands N's records, and fan-out applies only the replacement, whose revision is above `context_records_through`, so B gets no gap. |
| `watermark-of-registration-alone` | `deliveredOrGap` | At a change of scope, N's first watermark is its registration's alone rather than the older of its registration's and O's, so N's merged view passes a copy of O's that expired unread with no `retention` gap. |
| `rebuild-stores-held-copy` | `copiesOnce` | The rebuild after a restore stores again, as it passes each source, a copy or a registration marker whose id the restored mailbox stream still holds within its duplicate window, which nats-server drops as a duplicate. |
| `rebuild-skips-standing-marker` | `markerBeforeCompletion` | The rebuild writes no registration marker before a `rebuild_complete` where a marker of that pair already stands in the mailbox, so an activated context sees no change after its pair moved and came back, and one that is not activated finds its pair's marker only where the restore did not keep it. |
| `rebuild-marker-of-pair-at-completion` | `markerBeforeCompletion` | The rebuild's marker names the pair of the registration in force when it writes the `rebuild_complete`, not of the one in force at the restore boundary, and the rebuild stores it also where that pair lies above the boundary. On the path of `registeredAgainAboveBoundaryTest`, N, registered for B before the boundary, registers again above it for O's topic A after an A message; the rebuild writes the new pair's marker before O's copy of that message, which also breaks `sourceOrder`. N activates at that marker and passes the copy. The client's pair rule repairs this one: the new registration's own marker, a second marker of N's pair, starts N's view again, so N gets the copy and `deliveredOrGap` holds. Without that step, a client that takes a second marker of its own pair as nothing loses the copy. |
| `mailbox-seq-lowered-by-old-copy` | `mailboxSeqKept` | A client that reads its own copy again in a read from 0 sets `mailbox_seq` to that copy's sequence, below the one it kept, where the library keeps the higher, as a position write requires; `activatedContextStartsAgainTest` fails too, at the first read after N's view starts again. |

Two faults no property sees, because the context they change only activates late or never, and each fails the scenario test named:

| Fault | Scenario test | What it breaks |
| --- | --- | --- |
| `own-place-marker-held-by-kept-copy` | `restoredCopyFenceTest` | A registration marker at its own place keeps its id across a restore of ENVOY_MAILBOXES, so the marker that the restore kept, at or below `restored_through`, holds its store, and N, registered above the forced restart's checkpoint, never activates. |
| `activated-context-passes-own-marker` | `activatedContextStartsAgainTest` | An activated context takes another marker of its own pair as nothing, so it does not read its view again after the rebuild of a restore of ENVOY_NOTIFICATIONS. |

The `ci` simulation searches each non-temporal patched model for the counterexample of its named property.
TLC checks `recoverySettles` and its `activation-at-kept-marker` fault through the temporal module at both `ci` and `deep`; `deep` runs on demand.
`restart-keeps-pre-restart-position` and `forced-restart-keeps-pre-stop-position` change separate branches of `restartOwner`, and `restart-keeps-old-term` the term both branches take.

No fault targets two rules: the receiver's `store_loss` at a change of `mailbox_stream_id`, and N's position written at its registration.
The marker rule covers the same messages first, since every context registered before a restore gets a `stream_replaced` marker that covers them, so no planted fault can show either rule failing.
Both stay because the native delivery design states them: the library writes a context's position "from its registration on", and a context whose `mailbox_stream_id` is no longer current "reports a `stream_replaced` gap"; without the second rule the model would write N's position under the new identity, which the design forbids.

No fault targets a third rule either: a new `mailbox_stream_id` voids a context's watermark.
The model's watermark is a clock epoch alone, with no `accounted_seq`, and the clock ticks once.
A watermark as new as the clock comes from a read that ended after the tick and passed every copy of its view stored before the tick, the only copies that can expire, and each copy that the view gains at a new identity was handled by its own mailbox's context, below that context's floor, or has a twin in the reader's own mailbox, above its activation point.
So a client that kept its old watermark across a new identity would report every gap the rule reports, and no planted fault can show the rule failing; it stays because the design states it.
The `ci` simulation of the `restore` and `restartRestore` profiles with that change finds no counterexample.

## Traces

[`TestEachOutcomeTraceDecodes`](../../../packages/envoy/modelreplay/deliverypromise/trace_test.go) runs each trace module of the model with `modelreplay.Quint`, seed `0x51a7`, 300 samples and 60 steps, and reads the ITF trace it writes through `modelreplay.ReadITF`.
A trace module starts from one profile and stops the system once a settled session holds a message with its outcome, then repeats that state, so the longest trace, which Quint writes, reached the outcome.
`restartTrace` starts from `restartRestore`, whose D1 and D2 are delivered from the start, so it stops only at a settled state after the restore, and the test checks that its trace takes the restart, the restore and a step of the rebuild, in that order, before it stops.
`forcedRestartTrace` stops only after a restore stopped the owner (`fencedOutSeen`, a variable of that module alone), a restore below the restart's mailbox fence and a settled delivery, and the test requires a second `restartOwner` after `restore`, before the rebuild.
Without `fencedOutSeen` a run reaches the other conditions with no forced restart: a restart whose copy step stored no third message installs its mailbox fence at the second, which a restore that keeps two messages keeps, and a restore that keeps every record keeps its copy fence.
The test checks that each state decodes, that the trace stops at a settled state holding the outcome and only repeats it afterwards, and that each `fate` entry names a session and a message of the decoded stream.
Install the pinned Quint tools as [Tools](../README.md#tools) says, then run `go -C packages/envoy test -count=1 -run '^TestEachOutcomeTraceDecodes$' ./modelreplay/deliverypromise` from the repository root.
The `TestTheClientMachineFollowsTheDeliveryPromiseModel<Module>` tests of [`replay_test.go`](../../../packages/envoy/modelreplay/nativeclient/replay_test.go) run each trace module the same way, one test per module, read twelve traces of each, and replay every step against `nativeclient`'s client state machine; run them with `go -C packages/envoy test -count=1 -run '^TestTheClientMachineFollowsTheDeliveryPromiseModel' ./modelreplay/nativeclient` from the repository root, the same Quint tools installed.
The permanent `notificationsRelandedTrace` and `notificationsAgainTrace` modules preserve fixed-seed histories in which an earlier context's durable watermark advances after N's registration.
They check both a re-landed registration pair and a second marker of an unchanged pair against the canonical first-watermark rule.

## Bounds

The window holds one frame, three owner terms exist, the clock ticks at most once, and each profile's budgets cap its environment events.
A takeover takes term 2, and only the restart profiles reach term 3: the optional restart takes term 2 and the forced restart after the profile's single restore term 3.
Each fence history and the owner key's writes are bounded by takeover, the optional restart and the forced restart.
The model keeps the owner key's writes and the checkpoints' revisions only while a restore of `envoy_fanout` can still read them, and the latest activation only while a restore can.
Each registration keeps its original captured epoch until a mailbox-identity change voids it.
A retired process keeps none of its fields, so no two states differ in those fields where no rule reads them.

The `ci` depth samples 10,000 runs of 40 steps at seed `0x51a7` in each row and runs each row's TLC with a 2G heap: with two workers in `delivery-promise` and with four in each split row.
Each continuing target keeps its original five-minute outer CI budget for all its descendants, including typecheck, simulation, exhaustive checks and planted faults.
The direct registered family's 300-second deadline includes its additional `restoredNSettled` witness, temporal baseline, named fault refutation and temporal-entry transpiles.
Each returning-registration proof target has a 60-second outer limit; its stage and property selections retain the same samples, steps, seed and event budgets, and the complete set retains every hold, witness and fault.
The exhaustive-only retained-prefix descriptors have a one-minute depth limit.
Rows partition registration order, the retained-mailbox prefix, or the clock's tick or publication relative to the restore; they do not lower a profile's event budgets, remove an invariant or weaken a planted fault.
`deep` samples 200,000 runs at a new seed each time.
