# Delivery promise

This model specifies the delivery promise of Envoy's native delivery: fan-out's durable copies from ENVOY_NOTIFICATIONS into ENVOY_MAILBOXES, and each session's catch-up and live delivery from its mailboxes.
[`delivery_promise.qnt`](delivery_promise.qnt) holds it; module `promise` holds the state, the actions and the body of each property, and module `deliveryPromise` the initial states, the step and the properties the manifest checks.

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
  After any of them, fan-out rebuilds from a source at or before the oldest source whose copies the mailbox stream may lack, never from a newer checkpoint or position, and writes new records only after the rebuild.
  The rebuild's boundary, Through, is ENVOY_NOTIFICATIONS' last sequence when the owner reads the recovery after the restore: the live owner reads it at the restore, and the forced restart's owner at its activation.
  The model lands every lost context record again in the restore's own step, so that read follows the landing wait; a restored stream keeps the positions of the records it lost, so Through is never below the rebuild's start.
  The rebuild copies every source up to Through in source order, as normal copying does: those that the restored mailbox stream may lack and those that the owner had not reached when the restore came.
  It applies the context records it passes and stores the registration marker of each registration it applies, with the `stream_replaced` marker that follows it, and the mailbox stream drops each copy or marker whose id its duplicate window holds, which a restore keeps.
  So the rebuild stores again only a copy or marker that the restore lost, or a copy that expired, with one exception: in a rebuild after a restore of ENVOY_MAILBOXES, a registration marker at its own place is stored under an id that takes in the rebuild's recovery id (point 3 of the marker rule that the next lines cite), so it lands above `restored_through` also where the restore kept the same registration's marker at or below it, and a duplicate answer at or below `restored_through` never counts as stored for it.
  A copy that expired is stored again more than 72 hours after its source's first store, past the suppression window of dispatch://INFRA-7053's spec, so a receiver may show it again, which that spec allows ("A retry after the guaranteed window can be delivered again"); the model's digest record, which keeps every source, counts it as a repeat.
  Only once it has passed Through does fan-out write a `rebuild_complete` marker in each mailbox registered at Through, and the rebuild's last step commits the checkpoint at Through and acknowledges through it, so the owner copies a source above Through only after that commit.
  Before those `rebuild_complete` markers the same step stores, in each of those mailboxes, after every copy the rebuild stored, the registration marker of the registration in force for its context at Through, naming the pair that registration resolves to when the step writes it, above `restored_through` (the rule of dispatch://INFRA-8633/comment/aae7ce6e-c0d5-4931-9a69-f376c769bab6).
  It is always a new message: its id takes in the rebuild's recovery id, the number of restores taken so far, of either stream or of `envoy_fanout`, and a tag for the rebuild's end that differs from a marker's own place, so it lands whether or not a marker of that pair already stands in the mailbox, at any age of the registration, and a crash re-run of the same rebuild stores it at most once.
  Fan-out builds it from its applied context state, not from a record: O, registered from the start, has no registration record, and its marker names its registration's pair as source 0.
  A registration committed above Through gets its marker only at its own place in source order, also where its record is stored before the step that writes the `rebuild_complete`.
  Where fan-out cannot resolve the registration in force at Through as the rebuild passes it, it holds that context's end phase and writes it at the release: once the registration resolves, its marker and then its `rebuild_complete`; once a later registration has replaced it, so that it never resolves, its `rebuild_complete` alone.
  A later restore replaces an end phase that an earlier rebuild still holds, so a mailbox gets only the latest rebuild's end-phase marker and `rebuild_complete`.
  While the rebuild runs, the owner commits as fan-out does: a live owner's recovery, after any of the three forms, commits the source it had reached before the restore, with the rebuild's decision, in the restore's own step and before the rebuild's first marker, and each commit during that rebuild names that source again; the forced restart's owner commits the rebuild's progress, the last source the rebuild has stored.
  Each such commit stores the rebuild's progress, after which the partition's next owner would resume.
  During a live owner's kept-checkpoint rebuild, a commit acknowledges through that checkpoint only when it advances the acknowledgement; otherwise both the acknowledgement bound and its checkpoint fact stay unchanged.
  Each restore that replaces the stored checkpoint keeps the highest checkpoint stored before it as the acknowledgement history that `ackedCovered` reads, so a nested restore does not forget a checkpoint that an acknowledgement still names.
  A forced restart's intermediate rebuild commit acknowledges no source, since the rebuild reads its sources itself.
  The forced restart's commit may name a source below the checkpoint its activation recovered, and so below a source the owner acknowledged before the stop; the rebuild that commit records copies every source up to Through again, so each acknowledged source above that checkpoint lies within it.
  A registration whose record a restore of ENVOY_NOTIFICATIONS lost and that the source lands again gets its registration marker at its new position, before `rebuild_complete`; a lost registration that a replacing registration took the place of gets no marker, and the replacing registration gets its own.

- A restart of the owner's process with the streams kept: neither stream nor `envoy_fanout` is restored or replaced, and there is no takeover.
  A restart is an activation, as each activation of fan-out is: it takes a new term, above the owner key's and every fence's, writes the owner key with that term at a new revision, installs a copy fence and a mailbox fence of that term, and retires the process it replaces.
  The restarted process knows no position beyond its checkpoint, so its position and its context and follow state return to the checkpoint's, it handles again each source it had passed after the checkpoint, and the mailbox stream drops each copy whose id its duplicate window holds, an unexpired one, so only a copy that expired is stored again.
  A restore after the restart rebuilds up to Through, past the source the restarted owner had reached, so no copy between the checkpoint and the position reached before the restart is lost.

- A forced stop after a restore returns a stream or `envoy_fanout` to a point before the owner's activation.
  ENVOY_MAILBOXES holds the mailbox fence history, and its kept prefix determines the newest fence at or below the restore point, or none.
  ENVOY_NOTIFICATIONS holds the copy fence history in the same way, and `envoy_fanout` the owner key's writes and each checkpoint's revision, so a restore of `envoy_fanout` puts back the newest owner key at or below the restored checkpoint's revision.
  The process remembers the mailbox fence and the owner-key revision its writes expect.
  If a restore puts back an older mailbox fence, an older copy fence or an older owner key, the owner stops at the restore and stores none of its markers.
  With no process active or acquiring, `restartOwner` then takes a term above every fence, recovers its checkpoint, writes the restore's markers at once only to the contexts its checkpoint registers, reads Through, and rebuilds from at or before its checkpoint up to Through, registrations included.
  Where the restore of ENVOY_MAILBOXES lost the registration marker of N, registered above that checkpoint, the rebuild stores N's registration marker again, with N's `stream_replaced` marker right after it, above `restored_through` and before `rebuild_complete`, and that registration marker activates N.
  N's first read under the new identity reports a `stream_replaced` gap, voids its old watermark and position, and starts at the new stream's first copy.

- Activation after a restore of ENVOY_MAILBOXES: under the new identity, a context's activation point is the first registration marker of its pair in force above `restored_through`, and never a `rebuild_complete`: the marker that the rebuild stores before the context's `rebuild_complete`, one that the rebuild stores again where the restore lost it, or one that fan-out stores for a registration it applies after the restore.
  A kept marker, at or below `restored_through`, activates no context, so a context reads its merged view, and the copies the other mailboxes of its session kept, until it reads a marker of its pair above `restored_through`.
  A context that is not activated takes a second marker of its own pair as nothing.
  An activated context that reads another marker of its own pair above its activation point starts its view again by INFRA-7053's rule R2: its `read_seq` goes back to 0, that marker becomes its activation point, and it reads its merged view again up to it.

- Retention: copies expire by their TTL, and a read whose watermark is older than the retention clock reports a `retention` gap.

- Absence: the partition owner retires the context of a session away for the retention period, under the copy fence and the rule in force; the session's next tail check registers it again with a `context_retired` gap.

- Repository authority: the owner writes pass records under the copy fence, a repository source waits for the pass that decides its project's freshness, and a stale project withholds the source with a `repository_withheld` marker.
  A pass's freshness is its covered time, the stored time of ENVOY_NOTIFICATIONS' newest record when the pass read its names, not the time it landed, so a pass that lands late decides nothing for a source that record is stale for.
  A pass names the identity of ENVOY_NOTIFICATIONS it read its names under, and only a pass that names the identity fan-out reads a source under decides that source, so after a restore of ENVOY_NOTIFICATIONS each source waits for the first pass under the new identity.

- The leading copy: partition 0 stores each pass first as its copy in ENVOY_CONTROL, naming the copy before it there, and then in ENVOY_NOTIFICATIONS, naming the pass subject's last record there, and stores the next pass's copy only once the pass is stored, so ENVOY_CONTROL leads by at most one pass.
  A copy and its pass carry the same decided fields: whether the pass names P as read, its covered epoch and the identity it names.
  A new owner takes the lead over at its activation, before its first pass: where ENVOY_CONTROL leads by one pass and no restore of ENVOY_NOTIFICATIONS came since its newest pass, it stores that copy's pass under its own term; after such a restore it stores no copy, which would name the earlier identity.
  A restore of ENVOY_NOTIFICATIONS that meets the owner's pass in flight, its copy stored and its pass record not, stops the owner, and the forced restart's owner computes its first pass under the new identity.
  Catch-up stores a witness on ENVOY_CONTROL conditional on the pass subject's last record, so its witness names the newest copy; it changes nothing of fan-out.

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
| `notificationsRestoreAuthority` | R on the repository topic G | one G message, one optional pass, one restore of ENVOY_NOTIFICATIONS alone, after which the owner, or the forced restart's owner where the restore met its pass in flight, writes its first pass under the new identity |
| `absence` | O on A | two A messages, one absence, one tick, one expiry, one absence retirement |
| `heldRestore` | O on A and C, after it handled two direct messages | one C message, N's registration on A and B, N's second registration on A, B and C, a loss of the pair of N's registration (`unavailableN`) and its return (`resolveN`), two restores of both streams |
| `splitHalves` | O on A, after it handled two direct messages | one direct message, N's registration, one restore of both streams, ENVOY_NOTIFICATIONS alone or `envoy_fanout` alone; no restart, tick or expiry |
| `repeatRestore` | O on A and C, after it handled two direct messages | one C message, N's registration on A and B, three restores: of ENVOY_NOTIFICATIONS alone, of `envoy_fanout`, or of ENVOY_NOTIFICATIONS back to the snapshot taken before the previous restore (`restoreNotificationsBack`, once) |

The two restart profiles restart the owner's process only where it had passed a source after its checkpoint, between a copy step and its commit, because anywhere else a restart leaves the process's position and state as they were.
Each takes its restore only after the restart.

The scenario tests (`run ...Test`) each walk one path of a profile, most of them a path that a planted fault breaks.
No row checks `heldRestore`: its five scenario runs walk the histories of the marker rule (dispatch://INFRA-8633/comment/aae7ce6e-c0d5-4931-9a69-f376c769bab6).
`heldUntilResolvedTest` (point 2): the restore keeps N's marker, fan-out cannot resolve N's registration as the rebuild passes Through, and once it resolves to the same pair the release writes N's marker above `restored_through` before N's `rebuild_complete`.
`replacedWhileHeldTest` (point 1's exception): N's second registration, above Through, replaces the unresolved one, N gets its `rebuild_complete` alone, and the second registration's marker comes at its own place.
`siblingCopyBeforeRegistrationTest` is the same history with a C message, which O accepts and N's first registration does not, published before N's second registration, and N reads O's copy of it through its merged view before it activates.
`registrationAboveBoundaryTest` (point 3): N's second registration is stored before the step that writes the `rebuild_complete`, the end phase still names N's first registration, and the second gets its marker only at its own place.
`laterRestoreReplacesOwedTest` (point 6): a second restore, read after the first rebuild has passed Through and while it still holds N's end phase, takes its place, and N gets one `rebuild_complete`, the second rebuild's.
`splitWithoutRegistrationTest` takes a restore with N never registered and checks that it belongs only to the before-registration half.
No row checks `repeatRestore` either.
`ownPlaceMarkerAfterRestoreTest` (point 3's id, INFRA-9024's history): fan-out stores N's marker at its own place and stops before it commits that source, ENVOY_MAILBOXES is restored keeping that marker at or below `restored_through`, and the next owner's rebuild stores it at its own place again under its recovery id, so it lands above `restored_through`; the end phase stores N's marker too.
`bothPlacesLandTest` (points 3 and 4): a rebuild that applies again a registration whose marker the restore kept stores both its marker at its own place and the end-phase marker of the same pair, and both land, since their ids differ by their place; N activates at the first and starts its view again at the second (R2).
`threeRestoresTest` (point 4): the first restore of ENVOY_NOTIFICATIONS keeps N's registration and its rebuild stores N's marker; the second loses N's record, which the source lands again at a new position, so N's pair moves, and a C message goes to O alone; the third returns ENVOY_NOTIFICATIONS to the snapshot before the second, N's pair comes back, and the third rebuild's marker of that pair lands although the first rebuild's marker of the same pair is still in the mailbox.
`fanoutAfterNotificationsTest` (point 4): after a restore of ENVOY_NOTIFICATIONS whose rebuild stores N's marker, a restore of `envoy_fanout` alone ends with N's marker of the same pair, which lands under the second rebuild's recovery id.

## Rows

The manifest checks the model in separate rows, each with its own `ci` limit, and CI runs the rows side by side.
`delivery-promise` checks the profiles with no restore.
`delivery-promise-notifications-restore-authority` checks the repository authority's restore of ENVOY_NOTIFICATIONS (`notificationsRestoreAuthority`), the one profile that writes a pass after a restore, in a row of its own, so the other rows keep their cost.
`delivery-promise` runs its `ci` depth in two legs, each held to the `ci` limit: the Quint stages, and the Go checks, whose fan-out replays of both arms share one trace cache, so each module's traces are generated once.
Each restore profile runs as split profiles (`SPLITS`), each in a row of its own.
A split runs as its base profile, but publishes only one of its messages, takes only one form of its restore, takes its restore only before or only after N's registration or the message's publish, or takes a restore of both streams only with the snapshots it names.
Those are a snapshot of ENVOY_MAILBOXES that keeps the owner's mailbox fence in force, or one that puts an older fence back; a snapshot of ENVOY_NOTIFICATIONS that keeps the restart's copy fence, the newest one, or one that loses it; a snapshot of ENVOY_MAILBOXES that keeps a number of messages, the restore's `k`, in a given range (`keepMin` to `keepMax`); and a snapshot of ENVOY_NOTIFICATIONS that keeps every record, or one that loses its newest records (`records`).
A base profile allows one message, one restore and one registration of N, and each of them, and the snapshots of each restore, are divided among its splits, so its splits' runs together are its runs:

- `k`: a restore of both streams keeps exactly one number of messages, and the `k` ranges of a profile's splits meet with no gap and no overlap, from 0 up.
- `records`: a restore of both streams keeps ENVOY_NOTIFICATIONS up to exactly one record `j`; `records: "kept"` takes `j` at the stream's length and `records: "lost"` every smaller `j`.
- N's registration: a profile's `register` budget is 1, so its one restore comes either before the registration (`spent: Map("register" -> false)`) or after it (`spent: Map("register" -> true)`).
- The message's publish: the same with the `publish` budget, which is 1 in the `restore`, `notificationsRestore` and `restartRestore` profiles.
- The clock's tick: a split can divide its restore by whether the tick budget of 1 is unspent or spent at the restore, using `spent: Map("tick" -> false)` or its `true` complement.

The `records` cut is not either fence cut.
It compares `j` with ENVOY_NOTIFICATIONS' length; the copy-fence cut compares `j` with the restart's copy-fence position, so a snapshot can keep that fence but lose newer records.
The mailbox-fence cut instead compares the newest fence retained by mailbox prefix `k` with the owner's fence.

The unsplit `delivery-promise-split-halves` row checks the four guard dimensions on the small `splitHalves` profile.
The guards and the check use the same functions: `keepMatches`, `recordsMatch` and `spentMatches`.
For each `k` cut at 0, 1 or 2, the lower interval uses `k <= last` and the upper interval its negation; the records and budget halves compare one condition with `true` or `false`.
The profile records the cut only at its restore, and the invariant requires exactly one half per dimension.
Its witnesses reach both halves and all three restore forms that the split rows use.
A restore of `envoy_fanout` changes no ENVOY_NOTIFICATIONS record, so it belongs to the records-kept half; a witness checks that case.
There is no mailboxes-only restore in this model, and the earlier-snapshot restore is confined to scenario tests, not split rows.
The `split-halves-overlap` fault makes the upper `k` interval start at the lower interval's last element, so the invariant must reject a reachable overlap.
This guard-check row supplies no fan-out replay traces.

Each row has a main module of its own: `deliveryPromise`, in [`delivery_promise.qnt`](delivery_promise.qnt), declares the properties and holds the scenario tests, and each restore row's module, in a file of its own under [`rows`](rows), imports `promise` from `delivery_promise.qnt` and declares the properties over its profile.
Every row's module takes each property's body from `promise` and imports no other row's module, since `quint compile --target=tlaplus`, which TLC reads, fails to flatten a module that imports `deliveryPromise` under a name.
Each row's module has a file of its own because that compile takes in every module of its main file: with every split's module in `delivery_promise.qnt`, 79 modules, each row's compile took 105 to 116 s on 4 arm64 CPUs, where it took 26 s with 28.

| Row | Module | Profile | Witnesses | Planted faults |
| --- | --- | --- | --- | --- |
| `delivery-promise` | `deliveryPromise` | `window`, `takeover`, `move`, `authority`, `absence` | `deliveredSeen`, `retentionGapSeen`, `contextRetiredGapSeen`, `repositoryWithheldGapSeen`, `quietFollowAfterTakeoverSeen`, `mergedViewSeen` | the first nine of the table below, `watermark-of-registration-alone`, `freshness-by-landing-time`, `copy-with-notification-chain-fields` and `covered-pair-changed-on-copy` |
| `delivery-promise-restore-streams-direct-unregistered` | `restoreStreamsDirectUnregisteredRow` | `restoreStreamsDirectUnregistered` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `floor-under-old-stream-id`, `rebuild-from-newer-checkpoint`, `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restore-streams-direct-registered-k0-records-kept` | `restoreStreamsDirectRegisteredK0RecordsKeptRow` | `restoreStreamsDirectRegisteredK0RecordsKept` | `deliveredSeen`, `retentionGapSeen` | `rebuild-from-newer-checkpoint`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restore-streams-direct-registered-k0-records-lost` | `restoreStreamsDirectRegisteredK0RecordsLostRow` | `restoreStreamsDirectRegisteredK0RecordsLost` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restore-streams-direct-registered-k1-records-kept-before-publish` | `restoreStreamsDirectRegisteredK1RecordsKeptBeforePublishRow` | `restoreStreamsDirectRegisteredK1RecordsKeptBeforePublish` | `deliveredSeen`, `retentionGapSeen` | `rebuild-stores-held-copy`, `rebuild-skips-registration-marker` |
| `delivery-promise-restore-streams-direct-registered-k1-records-kept-after-publish-before-tick` | `restoreStreamsDirectRegisteredK1RecordsKeptAfterPublishBeforeTickRow` | `restoreStreamsDirectRegisteredK1RecordsKeptAfterPublishBeforeTick` | `deliveredSeen`, `retentionGapSeen` | `rebuild-commit-past-unstored-write` |
| `delivery-promise-restore-streams-direct-registered-k1-records-kept-after-publish-after-tick` | `restoreStreamsDirectRegisteredK1RecordsKeptAfterPublishAfterTickRow` | `restoreStreamsDirectRegisteredK1RecordsKeptAfterPublishAfterTick` | `deliveredSeen`, `retentionGapSeen` | `rebuild-from-newer-checkpoint` |
| `delivery-promise-restore-streams-direct-registered-k1-records-lost` | `restoreStreamsDirectRegisteredK1RecordsLostRow` | `restoreStreamsDirectRegisteredK1RecordsLost` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restore-streams-direct-registered-k2` | `restoreStreamsDirectRegisteredK2Row` | `restoreStreamsDirectRegisteredK2` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `rebuild-from-newer-checkpoint`, `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restore-streams-direct-registered-k3-up-records-lost-before-tick` | `restoreStreamsDirectRegisteredK3UpRecordsLostBeforeTickRow` | `restoreStreamsDirectRegisteredK3UpRecordsLostBeforeTick` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` |  |
| `delivery-promise-restore-streams-direct-registered-k3-up-records-lost-after-tick` | `restoreStreamsDirectRegisteredK3UpRecordsLostAfterTickRow` | `restoreStreamsDirectRegisteredK3UpRecordsLostAfterTick` | `deliveredSeen`, `retentionGapSeen` | `activation-at-kept-marker` |
| `delivery-promise-restore-streams-direct-registered-k3-up-records-kept-before-publish` | `restoreStreamsDirectRegisteredK3UpRecordsKeptBeforePublishRow` | `restoreStreamsDirectRegisteredK3UpRecordsKeptBeforePublish` | `deliveredSeen`, `retentionGapSeen` |  |
| `delivery-promise-restore-streams-direct-registered-k3-up-records-kept-after-publish-before-tick` | `restoreStreamsDirectRegisteredK3UpRecordsKeptAfterPublishBeforeTickRow` | `restoreStreamsDirectRegisteredK3UpRecordsKeptAfterPublishBeforeTick` | `deliveredSeen`, `retentionGapSeen` | `rebuild-from-newer-checkpoint`, `rebuild-commit-past-unstored-write` |
| `delivery-promise-restore-streams-direct-registered-k3-up-records-kept-after-publish-after-tick` | `restoreStreamsDirectRegisteredK3UpRecordsKeptAfterPublishAfterTickRow` | `restoreStreamsDirectRegisteredK3UpRecordsKeptAfterPublishAfterTick` | `deliveredSeen`, `retentionGapSeen` | `rebuild-stores-held-copy`, `rebuild-skips-registration-marker`, `end-phase-marker-with-gap-markers`, `one-id-for-both-places` |
| `delivery-promise-restore-streams-topic-k0-records-kept` | `restoreStreamsTopicK0RecordsKeptRow` | `restoreStreamsTopicK0RecordsKept` | `deliveredSeen`, `retentionGapSeen` | `rebuild-from-newer-checkpoint`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restore-streams-topic-k0-records-lost` | `restoreStreamsTopicK0RecordsLostRow` | `restoreStreamsTopicK0RecordsLost` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restore-streams-topic-k1-records-kept` | `restoreStreamsTopicK1RecordsKeptRow` | `restoreStreamsTopicK1RecordsKept` | `deliveredSeen`, `retentionGapSeen` | `rebuild-from-newer-checkpoint`, `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restore-streams-topic-k1-records-lost` | `restoreStreamsTopicK1RecordsLostRow` | `restoreStreamsTopicK1RecordsLost` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restore-streams-topic-k2` | `restoreStreamsTopicK2Row` | `restoreStreamsTopicK2` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `rebuild-from-newer-checkpoint`, `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restore-streams-topic-k3-up` | `restoreStreamsTopicK3UpRow` | `restoreStreamsTopicK3Up` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `rebuild-from-newer-checkpoint`, `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restore-fanout` | `restoreFanoutRow` | `restoreFanout` | `deliveredSeen`, `retentionGapSeen` | `fanout-rebuild-from-newer-position`, `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-notifications-restore-direct-unregistered` | `notificationsRestoreDirectUnregisteredRow` | `notificationsRestoreDirectUnregistered` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-notifications-restore-direct-registered-records-kept` | `notificationsRestoreDirectRegisteredRecordsKeptRow` | `notificationsRestoreDirectRegisteredRecordsKept` | `deliveredSeen`, `retentionGapSeen` | `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-notifications-restore-direct-registered-records-lost-before-publish` | `notificationsRestoreDirectRegisteredRecordsLostBeforePublishRow` | `notificationsRestoreDirectRegisteredRecordsLostBeforePublish` | `deliveredSeen`, `retentionGapSeen` | `rebuild-skips-registration-marker` |
| `delivery-promise-notifications-restore-direct-registered-records-lost-after-publish-before-tick` | `notificationsRestoreDirectRegisteredRecordsLostAfterPublishBeforeTickRow` | `notificationsRestoreDirectRegisteredRecordsLostAfterPublishBeforeTick` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `rebuild-stores-held-copy` |
| `delivery-promise-notifications-restore-direct-registered-records-lost-after-publish-after-tick` | `notificationsRestoreDirectRegisteredRecordsLostAfterPublishAfterTickRow` | `notificationsRestoreDirectRegisteredRecordsLostAfterPublishAfterTick` | `deliveredSeen`, `retentionGapSeen` | `rebuild-commit-past-unstored-write` |
| `delivery-promise-notifications-restore-topic-unregistered` | `notificationsRestoreTopicUnregisteredRow` | `notificationsRestoreTopicUnregistered` | `deliveredSeen`, `retentionGapSeen` | `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-notifications-restore-topic-registered` | `notificationsRestoreTopicRegisteredRow` | `notificationsRestoreTopicRegistered` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `marks-only-applied-contexts`, `affected-by-landing-position`, `registration-not-landed-again`, `affected-by-replacing-registration`, `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-notifications-restore-authority` | `notificationsRestoreAuthorityRow` | `notificationsRestoreAuthority` | `deliveredSeen`, `repositoryWithheldGapSeen`, `storeLossGapSeen` | `copied-pass-index-under-new-identity`, `copy-into-restored-stream`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-direct-kept-unregistered` | `restartRestoreDirectKeptUnregisteredRow` | `restartRestoreDirectKeptUnregistered` | `deliveredSeen`, `retentionGapSeen` | `restart-keeps-old-term`, `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-direct-kept-registered-records-kept-before-publish` | `restartRestoreDirectKeptRegisteredRecordsKeptBeforePublishRow` | `restartRestoreDirectKeptRegisteredRecordsKeptBeforePublish` | `deliveredSeen`, `retentionGapSeen` | `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-direct-kept-registered-records-kept-after-publish-before-tick` | `restartRestoreDirectKeptRegisteredRecordsKeptAfterPublishBeforeTickRow` | `restartRestoreDirectKeptRegisteredRecordsKeptAfterPublishBeforeTick` | `deliveredSeen`, `retentionGapSeen` |  |
| `delivery-promise-restart-restore-direct-kept-registered-records-kept-after-publish-after-tick` | `restartRestoreDirectKeptRegisteredRecordsKeptAfterPublishAfterTickRow` | `restartRestoreDirectKeptRegisteredRecordsKeptAfterPublishAfterTick` | `deliveredSeen`, `retentionGapSeen` |  |
| `delivery-promise-restart-restore-direct-kept-registered-records-lost` | `restartRestoreDirectKeptRegisteredRecordsLostRow` | `restartRestoreDirectKeptRegisteredRecordsLost` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `restart-keeps-old-term`, `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-direct-older-unregistered-k0` | `restartRestoreDirectOlderUnregisteredK0Row` | `restartRestoreDirectOlderUnregisteredK0` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `forced-restart-keeps-pre-stop-position`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-direct-older-unregistered-k1` | `restartRestoreDirectOlderUnregisteredK1Row` | `restartRestoreDirectOlderUnregisteredK1` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `forced-restart-keeps-pre-stop-position`, `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-direct-older-unregistered-k2` | `restartRestoreDirectOlderUnregisteredK2Row` | `restartRestoreDirectOlderUnregisteredK2` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `forced-restart-keeps-pre-stop-position`, `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-direct-older-unregistered-k3-up` | `restartRestoreDirectOlderUnregisteredK3UpRow` | `restartRestoreDirectOlderUnregisteredK3Up` | `deliveredSeen`, `retentionGapSeen` |  |
| `delivery-promise-restart-restore-direct-older-registered-copy-lost-k0` | `restartRestoreDirectOlderRegisteredCopyLostK0Row` | `restartRestoreDirectOlderRegisteredCopyLostK0` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-direct-older-registered-copy-lost-k1` | `restartRestoreDirectOlderRegisteredCopyLostK1Row` | `restartRestoreDirectOlderRegisteredCopyLostK1` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-direct-older-registered-copy-lost-k2-up` | `restartRestoreDirectOlderRegisteredCopyLostK2UpRow` | `restartRestoreDirectOlderRegisteredCopyLostK2Up` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-direct-older-registered-copy-kept-k0-records-lost` | `restartRestoreDirectOlderRegisteredCopyKeptK0RecordsLostRow` | `restartRestoreDirectOlderRegisteredCopyKeptK0RecordsLost` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-direct-older-registered-copy-kept-k0-records-kept-before-publish` | `restartRestoreDirectOlderRegisteredCopyKeptK0RecordsKeptBeforePublishRow` | `restartRestoreDirectOlderRegisteredCopyKeptK0RecordsKeptBeforePublish` | `deliveredSeen`, `retentionGapSeen` | `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-direct-older-registered-copy-kept-k0-records-kept-after-publish` | `restartRestoreDirectOlderRegisteredCopyKeptK0RecordsKeptAfterPublishRow` | `restartRestoreDirectOlderRegisteredCopyKeptK0RecordsKeptAfterPublish` | `deliveredSeen`, `retentionGapSeen` | `forced-restart-keeps-pre-stop-position`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-direct-older-registered-copy-kept-k1-records-lost` | `restartRestoreDirectOlderRegisteredCopyKeptK1RecordsLostRow` | `restartRestoreDirectOlderRegisteredCopyKeptK1RecordsLost` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-direct-older-registered-copy-kept-k1-records-kept-before-publish` | `restartRestoreDirectOlderRegisteredCopyKeptK1RecordsKeptBeforePublishRow` | `restartRestoreDirectOlderRegisteredCopyKeptK1RecordsKeptBeforePublish` | `deliveredSeen`, `retentionGapSeen` | `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-direct-older-registered-copy-kept-k1-records-kept-after-publish-before-tick` | `restartRestoreDirectOlderRegisteredCopyKeptK1RecordsKeptAfterPublishBeforeTickRow` | `restartRestoreDirectOlderRegisteredCopyKeptK1RecordsKeptAfterPublishBeforeTick` | `deliveredSeen`, `retentionGapSeen` | `forced-restart-keeps-pre-stop-position`, `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-direct-older-registered-copy-kept-k1-records-kept-after-publish-after-tick` | `restartRestoreDirectOlderRegisteredCopyKeptK1RecordsKeptAfterPublishAfterTickRow` | `restartRestoreDirectOlderRegisteredCopyKeptK1RecordsKeptAfterPublishAfterTick` | `deliveredSeen`, `retentionGapSeen` | `forced-restart-keeps-pre-stop-position`, `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-direct-older-registered-copy-kept-k2-up-k3-up` | `restartRestoreDirectOlderRegisteredCopyKeptK3UpRow` | `restartRestoreDirectOlderRegisteredCopyKeptK3Up` | `deliveredSeen`, `retentionGapSeen` | `forced-restart-keeps-pre-stop-position`, `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-direct-older-registered-copy-kept-k2-up-k2-records-kept-before-publish` | `restartRestoreDirectOlderRegisteredCopyKeptK2RecordsKeptBeforePublishRow` | `restartRestoreDirectOlderRegisteredCopyKeptK2RecordsKeptBeforePublish` | `deliveredSeen`, `retentionGapSeen` | `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-direct-older-registered-copy-kept-k2-up-k2-records-kept-after-publish` | `restartRestoreDirectOlderRegisteredCopyKeptK2RecordsKeptAfterPublishRow` | `restartRestoreDirectOlderRegisteredCopyKeptK2RecordsKeptAfterPublish` | `deliveredSeen`, `retentionGapSeen` | `forced-restart-keeps-pre-stop-position`, `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-direct-older-registered-copy-kept-k2-up-k2-records-lost` | `restartRestoreDirectOlderRegisteredCopyKeptK2RecordsLostRow` | `restartRestoreDirectOlderRegisteredCopyKeptK2RecordsLost` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-topic-kept-k0` | `restartRestoreTopicKeptK0Row` | `restartRestoreTopicKeptK0` | `deliveredSeen`, `retentionGapSeen` |  |
| `delivery-promise-restart-restore-topic-kept-k1` | `restartRestoreTopicKeptK1Row` | `restartRestoreTopicKeptK1` | `deliveredSeen`, `retentionGapSeen` |  |
| `delivery-promise-restart-restore-topic-kept-k2` | `restartRestoreTopicKeptK2Row` | `restartRestoreTopicKeptK2` | `deliveredSeen`, `retentionGapSeen` | `restart-keeps-old-term`, `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-topic-kept-k3-up` | `restartRestoreTopicKeptK3UpRow` | `restartRestoreTopicKeptK3Up` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `restart-keeps-old-term`, `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-topic-older-copy-lost-k0` | `restartRestoreTopicOlderCopyLostK0Row` | `restartRestoreTopicOlderCopyLostK0` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-topic-older-copy-lost-k1` | `restartRestoreTopicOlderCopyLostK1Row` | `restartRestoreTopicOlderCopyLostK1` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-topic-older-copy-lost-k2-up` | `restartRestoreTopicOlderCopyLostK2UpRow` | `restartRestoreTopicOlderCopyLostK2Up` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-topic-older-copy-kept-k0-records-kept` | `restartRestoreTopicOlderCopyKeptK0RecordsKeptRow` | `restartRestoreTopicOlderCopyKeptK0RecordsKept` | `deliveredSeen`, `retentionGapSeen` | `forced-restart-keeps-pre-stop-position`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-topic-older-copy-kept-k0-records-lost` | `restartRestoreTopicOlderCopyKeptK0RecordsLostRow` | `restartRestoreTopicOlderCopyKeptK0RecordsLost` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-topic-older-copy-kept-k1-up-k2` | `restartRestoreTopicOlderCopyKeptK2Row` | `restartRestoreTopicOlderCopyKeptK2` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `forced-restart-keeps-pre-stop-position`, `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-topic-older-copy-kept-k1-up-k3-up` | `restartRestoreTopicOlderCopyKeptK3UpRow` | `restartRestoreTopicOlderCopyKeptK3Up` | `deliveredSeen`, `retentionGapSeen` | `forced-restart-keeps-pre-stop-position`, `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-topic-older-copy-kept-k1-up-k1-records-kept-before-publish` | `restartRestoreTopicOlderCopyKeptK1RecordsKeptBeforePublishRow` | `restartRestoreTopicOlderCopyKeptK1RecordsKeptBeforePublish` | `deliveredSeen`, `retentionGapSeen` | `forced-restart-keeps-pre-stop-position`, `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-topic-older-copy-kept-k1-up-k1-records-kept-after-publish` | `restartRestoreTopicOlderCopyKeptK1RecordsKeptAfterPublishRow` | `restartRestoreTopicOlderCopyKeptK1RecordsKeptAfterPublish` | `deliveredSeen`, `retentionGapSeen` | `forced-restart-keeps-pre-stop-position`, `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-restore-topic-older-copy-kept-k1-up-k1-records-lost` | `restartRestoreTopicOlderCopyKeptK1RecordsLostRow` | `restartRestoreTopicOlderCopyKeptK1RecordsLost` | `deliveredSeen`, `retentionGapSeen`, `storeLossGapSeen` | `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-fanout-restore-direct-unregistered` | `restartFanoutRestoreDirectUnregisteredRow` | `restartFanoutRestoreDirectUnregistered` | `deliveredSeen`, `retentionGapSeen` | `restart-keeps-pre-restart-position`, `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-fanout-restore-direct-registered` | `restartFanoutRestoreDirectRegisteredRow` | `restartFanoutRestoreDirectRegistered` | `deliveredSeen`, `retentionGapSeen` | `restart-keeps-pre-restart-position`, `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-fanout-restore-topic-unregistered` | `restartFanoutRestoreTopicUnregisteredRow` | `restartFanoutRestoreTopicUnregistered` | `deliveredSeen`, `retentionGapSeen` | `restart-keeps-pre-restart-position`, `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-restart-fanout-restore-topic-registered` | `restartFanoutRestoreTopicRegisteredRow` | `restartFanoutRestoreTopicRegistered` | `deliveredSeen`, `retentionGapSeen` | `restart-keeps-pre-restart-position`, `rebuild-stores-held-copy`, `rebuild-commit-past-unstored-write`, `rebuild-skips-registration-marker` |
| `delivery-promise-split-halves` | `splitHalvesRow` | `splitHalves` | `registerBeforeSeen`, `registerAfterSeen`, `publishBeforeSeen`, `publishAfterSeen`, `recordsKeptSeen`, `recordsLostSeen`, `keepZeroSeen`, `keepAboveZeroSeen`, `keepAtMostOneSeen`, `keepAboveOneSeen`, `keepAtMostTwoSeen`, `keepAboveTwoSeen`, `streamsRestoreSeen`, `notificationsRestoreSeen`, `fanoutRestoreSeen`, `fanoutRecordsKeptSeen` | `split-halves-overlap` |

Each split lists only the witnesses it reaches and the planted faults it catches.
The union of a parent's splits retains each witness and planted fault of that parent.
The table lists the coverage of each split rather than assigning every fault to every split of its base profile.

`floor-under-old-stream-id` and `activation-at-kept-marker` break N's reading of a copy in O's mailbox.
O, on topic A, gets no copy of a B message, so neither fault belongs to the topic-only rows.
The four faults of a restore of ENVOY_NOTIFICATIONS each lose a B message that only N accepts, so they belong only to the topic rows whose restore follows N's registration.
`restart-keeps-old-term` needs a restore that keeps the restarted owner's mailbox fence but loses its copy fence; the `older` rows instead stop the owner and force another activation.
`fanout-rebuild-from-newer-position` changes the restore of `envoy_fanout`, which only the restore-fanout row takes.
`rebuild-stores-held-copy` needs a rebuilt copy whose id the restored mailbox stream still holds, so rows whose restore keeps no mailbox item cannot catch it.
`rebuild-commit-past-unstored-write` needs a commit before the rebuild's last step.
`rebuild-skips-registration-marker` needs the rebuild's end phase, where a context registered from the start gets a marker despite having no registration record.
`end-phase-marker-with-gap-markers` and `one-id-for-both-places` run on `delivery-promise-restore-streams-direct-registered-k3-up-records-kept-after-publish-after-tick`, where a mailbox restore keeps N's registration marker at or below `restored_through` and the rebuild stores both places.
A split whose guard prevents every restore reaches neither of those rebuild faults.

Every restore row checks the twelve hold properties.
`delivery-promise` and `delivery-promise-notifications-restore-authority` also check the seven of the repository authority and the control store, from `latePassDecidesNothing` on, since only their profiles write a pass or publish a repository source.
`delivery-promise` also runs `tracesDecode` and the scenario tests.
The guard-check row checks `splitHalves` instead.
A restore of `envoy_fanout` loses no record, so its rows reach no `store_loss` gap.
The other rows list `storeLossGapSeen` only where their snapshot and event cuts permit that gap.

## Properties

Each property is a non-temporal invariant with no `stage`, so `simulate` samples it and TLC decides it.

| Property | Kind | What it checks |
| --- | --- | --- |
| `deliveredOrGap` | hold | Once every session is quiescent, each eligible message is delivered or has an explicit gap: `retention`, `store_loss`, `context_retired` or `repository_withheld`. |
| `othersUndelayed` | hold | A session's promise holds once fan-out and that session's own clients are quiescent, whatever another session's full or stalled window does. |
| `windowNoLoss` | hold | No context's `mailbox_seq` passes a copy of its own mailbox that its session neither handled nor has a gap for. |
| `quietFollowApplies` | hold | Each process that believes it is active holds every follow record below its position, so an accepted quiet follow applies after takeover. |
| `formerOwnerRefused` | hold | The checkpoint stored after the owner key's last write is the owner's, each fan-out write in either stream carries the term of the fence in force where it landed, and each stream's fences rise, each fence's term above the one before it. |
| `ackAtCheckpoint` | hold | Each acknowledgement acknowledges no source above the checkpoint its own step stores, and the acknowledged sources' copy steps completed. |
| `ackedCovered` | hold | Each acknowledged source is at or below the newest checkpoint stored, which a restore of `envoy_fanout` can return to an older one, or lies, below its Through, within the open rebuild of a forced restart that the checkpoint records, whose commits name the rebuild's progress. |
| `sourceOrder` | hold | Each session's copies and source markers appear in its mailboxes in source order, apart from the repeats fan-out stores once an earlier copy expired. |
| `copiesOnce` | hold | No mailbox holds two unexpired messages with one id: the mailbox stream drops a write whose id its duplicate window holds, across a restore too, so fan-out stores again only a copy that expired. A registration marker's id also takes in a recovery id and its place, the rebuild's end or its own place in source order, so a mailbox may hold one registration marker of a registration for each rebuild and place. |
| `rolledBackOwnerStoresNothing` | hold | An owner that activated, by takeover or by a restart, after the point to which a restore returns `envoy_fanout` or ENVOY_NOTIFICATIONS stores no copy or marker from that restore on until it activates again. |
| `rebuildProgressStored` | hold | While a rebuild runs, the progress its newest commit stored names only sources whose copies and markers the rebuild has stored, so the partition's next owner, which resumes after that progress, skips no write the rebuild still owes. |
| `markerBeforeRebuildComplete` | hold | Each `rebuild_complete` in the mailbox of a context registered at the newest rebuild's Through has before it, after the rebuild's last rebuilt copy, the marker of the pair that the registration in force for that context at Through resolved to, except where that registration never resolved, or where its pair lies above the boundary, whose marker stands at the pair's own place (point 3 of dispatch://INFRA-8633/comment/aae7ce6e-c0d5-4931-9a69-f376c769bab6). `fanout.through` keeps that Through, and `fanout.rebuiltTo` the mailbox's length before the end phase, after the rebuild ends. The second exception never applies in this model: the source lands each lost record again at or below Through, so the registration in force at Through, and its pair, lie at or below it. |
| `splitHalves` | hold | In the unsplit guard-check row, every recorded restore belongs to exactly one half of the `k`, records, registration and publication cuts. |
| `latePassDecidesNothing` | hold | Fan-out copies a repository source only once a pass naming P as read covered a record of the source's epoch or a later one, and withholds it only once a pass covered such a record, whatever epoch the pass landed in. |
| `controlLeadsByOnePass` | hold | Each pass in ENVOY_NOTIFICATIONS had, when its write was sent, the decided fields of ENVOY_CONTROL's newest copy, and ENVOY_CONTROL leads ENVOY_NOTIFICATIONS by at most one pass, except after a restore of ENVOY_NOTIFICATIONS, until the first pass under its new identity. |
| `passChainsDecode` | hold | Each record on a pass subject decodes as a link of its chain in the stream that stores it: its `predecessor_seq` is below its own sequence and names the subject's record before it there. |
| `copyMatchesPass` | hold | Each copy's decided fields equal its pass's. |
| `witnessOnNewestPass` | hold | No witness of catch-up's passes against a pass that a later pass in either store supersedes. |
| `decidedOnlyByStoredPass` | hold | No repository source is decided against a pass that ENVOY_NOTIFICATIONS lacks. |
| `noPassOfEarlierIdentityDecides` | hold | No pass decides under an earlier identity: each repository source's copy or marker has a deciding pass that names the identity of ENVOY_NOTIFICATIONS fan-out read the source under. |
| `deliveredSeen` and the four `...GapSeen` | witness | A settled state with a delivered message, or with a gap of each kind. |
| `quietFollowAfterTakeoverSeen` | witness | The new owner copied a message that only the quiet follow admits, and s1 holds it. |
| `mergedViewSeen` | witness | N delivered, through its merged view, a copy only O's mailbox holds and O never handled. |
| `tracesDecode` | hold, Go | [`TestEachOutcomeTraceDecodes`](../../../packages/envoy/modelreplay/deliverypromise/trace_test.go) generates one ITF trace of each outcome, one of `restartRestore` and one of its forced-restart path, and decodes each through `modelreplay`'s reader. |

The model states the control store's invariants over the state it keeps, with these choices:

- ENVOY_CONTROL keeps one identity, since no profile restores it, so a pass's ENVOY_CONTROL identity is current whenever its write is sent, and `noPassOfEarlierIdentityDecides` reads ENVOY_NOTIFICATIONS' identity alone.
  The copy fence stands for partition 0's control fence too: one acquisition installs both, so the copy fence refuses a deposed owner's copy where the control fence would.

- While a term's pass is in flight, its copy stored and its pass record not, that term's process takes no other step (`stepping`), because one goroutine runs the owner's pass and its other steps.
  Other terms, a restore with its writer hold, and whatever stops the term still interleave with the pass.

- `witnessOnNewestPass` checks only catch-up's newest witness.
  That is enough as a property of each state: each witness is checked in the state that stores it, before a later witness replaces it.

- `controlLeadsByOnePass` compares each pass with ENVOY_CONTROL's newest copy when its write was sent (`newest`), and `copyMatchesPass` compares it with its own copy (`copy`).
  The pass record keeps both only for these properties, and both name one copy unless the writer breaks its order: a pass sent with no copy of its own, or after a newer copy, breaks the first alone, and a copy whose decided fields are not its pass's breaks the second.

- `noPassOfEarlierIdentityDecides` needs `Item.nid`, the identity of ENVOY_NOTIFICATIONS fan-out read a repository source under, since a pass's identity alone does not say whether its source was decided before or after the restore.
  Its fault, `copied-pass-index-under-new-identity`, lets a pass of the earlier identity decide under the new one: the model has no authority index and no catch-up visibility, so that decision of fan-out's stands for a read of a copied pass's index under the new identity.

- `decidedOnlyByStoredPass` has no fault, because it holds by the model's construction.
  `freshness`, the one rule that decides a repository source, reads only the pass records of `stream` that `deciding` keeps: those not lost that name the identity in force; it never reads a copy in ENVOY_CONTROL or the writer's pass in flight.
  Every pass a restore lost names the earlier identity, so dropping either condition of `deciding` alone leaves the property holding; a fault would have to drop both, or have `freshness` read ENVOY_CONTROL.

## Assumptions

Fairness: the fan-out processes' copy, commit and acquisition steps, the owner's forced restart once it stopped and no process is active or acquiring, the rebuild after a restore, the release of an end phase it holds, a pass while a repository source waits for one, a pass record whose copy is stored while its writer's process runs, and each client's reads, live frames, heartbeat, reconnection, recovery from a stalled handler and the library's completion of a change of scope are weakly fair.
Publishing, frame loss, stalls, absence, takeover, optional process restart, restore, expiry, the clock, the absence retirement, N's registrations (`registerN`, `reregisterN`), the loss and return of the pair of N's registration (`unavailableN`, `resolveN`), O's retirement by the library (`retireO`), passes no source waits for and catch-up's witness are not.
A run is quiescent where no fair action is enabled, and `deliveredOrGap` and `othersUndelayed` check the promise there, so each is an invariant that stands for the promise under that fairness.
`settled` and `quiescentFor` read the guards the fair actions use, so a fault that changes a guard changes quiescence with it.

Retention: one tick of the clock stands for the mailbox retention, and every profile with a change of scope or a restore, as `absence`, takes one tick and one expiry.
A copy stored before the last tick may expire.
A read spans no tick, standing for the margins D and 2S of the watermark rule, and a read whose watermark is older than the clock reports a `retention` gap that covers each expired copy it passes.
A new context takes the older watermark of its registration's and O's, and none when O's position names an old stream; a new `mailbox_stream_id` voids a context's watermark.
Only the epochs that freshness and expiry read are kept: a repository source's and a pass record's, and a copy's; every other record and every marker carries epoch 0.
A pass's covered epoch is the epoch of the newest record ENVOY_NOTIFICATIONS holds; the profiles that take a pass, `takeover`, `authority` and `notificationsRestoreAuthority`, hold no record of another kind stored after a tick, so that epoch is the record's own.

Message ids: a copy's id is its mailbox, its kind and its source, and the mailbox stream drops a write whose id its duplicate window holds, an unexpired message with the same id; normal copying and the rebuild after a restore follow this one rule, so each stores again a copy that expired, which the window no longer holds.
A registration marker's id also takes in a recovery id and a tag of its place (`rec` and `tag` of an item): the rebuild's end-phase marker takes the number of restores taken so far (`recoveryId`) and the tag of the rebuild's end; a marker at its own place takes the tag of its own place, and in a rebuild after a restore of ENVOY_MAILBOXES that rebuild's recovery id (`fanout.rebuildRec`), else none.
So the end-phase marker lands as a new message after every restore, whatever the window holds, and a crash re-run of the same rebuild stores it once.
The duplicate window holds across a restore through a snapshot (`TestTheDuplicateWindowHoldsAcrossASnapshotRestore` in [`packages/envoy/internal/testnats`](../../../packages/envoy/internal/testnats/duplicate_window_live_test.go) pins it on three replicas of nats-server 2.15.4), so the rebuild after a restore also drops a copy that the stream holds unexpired, and stores again only a copy that the restore lost or that expired.
Each session's digest record is keyed by the source and keeps every source, so a copy handled through another mailbox, or a copy that expired and that fan-out stored again, is a repeat.
A copy that expired is stored again after the suppression window of dispatch://INFRA-7053's spec, 72 hours from its publication's first store, which a receiver's handled record need not outlast, so in the system it can be delivered again, as that spec allows; the model counts it as a repeat.
The records fan-out stores carry no message id; the fences condition them instead.

Repository authority: an epoch of the clock is the 60 seconds of the freshness rule, so a pass whose covered record is of the source's epoch read its names at most 60 seconds before the source, and one whose covered record is of an older epoch more than 60 seconds before it, whenever it landed.
The model takes a pass's read of its names and the store of its copy in one step, and the store of its pass record in a later one, so a pass lands late where the clock ticked after the newest record it covered, and a pass can land after a source and cover an older record; only a pass that covered the source's epoch or a later one decides it.
The set in force maps the repository to project P, which R's scope sees.
The pass that put it in force was stored an epoch before the run's first record (`BEFORE_RUN`), as the replay's setup stores it, so a pass that covers no record of the run decides for none of its sources.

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
A restore and the live owner's next write attempt are one transition: the owner stops there when the restore put back an older fence or owner key, or when its writer holds a pass whose copy is stored, whose write gets no answer under the restore's writer hold, and otherwise stores the restore's markers.
The model keeps the checkpoint recovery and marker recipients, but leaves out restart timing, retries and the process supervisor.
An identity-change gap is counted in the client's `streamGaps`, and its `store_loss` entries in `fate` name the messages it covers.
A `stream_replaced` gap names the messages it covers, which the model computes from the lost records themselves; fan-out and the library read none of them, and the gap's interval, from `restored_through` + 1, stands for them.
After the source lands a lost registration record again, the registration's resolved pair is the record's new position; the library's answer to a changed pair, `read_seq` again at 0 with the new pair's marker as its activation point, is left out, so the context keeps its first pair, and where fan-out never stored that pair's marker it reads its merged view, its own mailbox included, from then on.
Normal copying, as the rebuild does, drops a write whose id the duplicate window holds, also after a restore, and stores again a copy that expired; a marker never expires.
The history of point 3 in which a kept registration's head record lands again above the boundary has no path here: a record that lands again lies at or below Through and moves its registration's pair, and the profiles hold no follow record, so the model has neither that run nor a fault for it; fan-out's Go tests cover it.
The `repeatRestore` profile, which takes a restore of ENVOY_NOTIFICATIONS, one of `envoy_fanout`, and one of ENVOY_NOTIFICATIONS back to the snapshot taken before the previous restore, runs only in scenario tests: no row explores it, so no row's state space grows, and no row takes two restores of one context's pair.
Every profile but `heldRestore` and `repeatRestore` takes at most one restore, and no event can restart the owner or take its partition over while a rebuild is open: a restore stops the owner only in the restore's own step, before any rebuild opens, the optional restart comes before the restore, and no restore profile takes the partition over.
So no later restore replaces an open rebuild in a row, and no next owner reads a rebuild's stored decision: the model keeps the decision and the progress its commits store in `rebuildAt`, `rebuildTo`, `rebuildKept` and `progress`, which no restart touches, and drops them at `rebuild_complete`; it keeps the newest rebuild's Through in `through`.
The model holds the partition where fan-out holds one session: an end phase that the rebuild owes a context whose registration it cannot resolve at Through (`owed`) stops every copy until its release, which keeps the held session's source order.
A registration is unresolved while `env.unresolved` names its record, and the model resolves a registration to its record's position, so one that resolves later resolves to the pair it had at Through; only `heldRestore` leaves a registration unresolved, so no row reaches a hold.
No source expires before fan-out copies it.
Moves only widen scope, and no context unfollows.
It leaves out the 24-hour context rewrite, fence refresh, liveness, AckWait and outstanding pulls, the catch-up service's admission queue and context cap, dead letters, the `outcome` and `repeats` fields and the crash of a host handler between its effect and its receipt.
The authority writer's change records and repositories that share a key are not modelled.
Passes name no authority index, and a pass's covered pair keeps only its record's epoch.
The model keeps only the pass subject of ENVOY_CONTROL, with partition 0's copies, whose list index stands for the sequence, and catch-up's newest witness; it leaves out the validation records on either pass subject, catch-up's confirmations and visibility reads, the stream's age and a restore of ENVOY_CONTROL, so its identity is current at every write.
The copy fence stands for the control fence too, since one acquisition installs both and no profile restores ENVOY_CONTROL.
A restored ENVOY_NOTIFICATIONS goes on from its snapshot's last sequence, so a record stored after the restore takes the sequence of a record the restore lost (`seqOf`); the model keeps the lost record at its position, which names the publication.
Each profile takes its own environment events, so the model does not combine, for example, a takeover with a restore.

## Planted faults

Each patch under [`faults/`](faults/) applies with `-p1` and gives a counterexample of the property the manifest names, in the row that lists it (see [Rows](#rows)).

| Fault | Property | What it breaks |
| --- | --- | --- |
| `full-window-loses-work` | `windowNoLoss` | A full window advances the position past the frames it discards. |
| `ack-before-copy` | `ackAtCheckpoint` | The source is acknowledged before its copy step. |
| `ack-above-checkpoint` | `ackedCovered` | The commit step acknowledges its source but stores the checkpoint at the source before it, with no rebuild open, so the source stays acknowledged above every checkpoint stored. |
| `quiet-follow-on-later-traffic` | `quietFollowApplies` | The state batch carries eligibility changes only with message traffic. |
| `stale-owner-commit` | `formerOwnerRefused` | The state batch does not check the owner key's revision. |
| `tail-without-heartbeat` | `deliveredOrGap` | The heartbeat does not compare the tail with the position, so a lost tail republish is never read. |
| `withheld-without-gap` | `deliveredOrGap` | A stale-authority source is withheld with no `repository_withheld` marker. |
| `inherited-source-seq-skip` | `deliveredOrGap` | N inherits O's `source_seq` and skips copies at or below it. |
| `live-before-activation` | `deliveredOrGap` | N handles a live frame before its activation point. |
| `floor-under-old-stream-id` | `deliveredOrGap` | The merged view takes O's `mailbox_seq` as its floor under an old `mailbox_stream_id`. |
| `rebuild-from-newer-checkpoint` | `deliveredOrGap` | The rebuild after a restore starts from fan-out's checkpoint, newer than the restored mailbox stream, so a lost copy whose source survived is never written again. |
| `fanout-rebuild-from-newer-position` | `deliveredOrGap` | After a restore of `envoy_fanout`, the owner's process goes on from its newer pre-restore position with the restored, older context state, so a registration applied after the restored checkpoint is lost. |
| `activation-at-kept-marker` | `deliveredOrGap` | After a restore of ENVOY_MAILBOXES, a context activates at its registration marker that the restore kept, at or below `restored_through`, and leaves its merged view before the rebuild's marker of its pair above `restored_through`, so it misses a copy of a lost record that only another mailbox of its session kept. |
| `restart-keeps-pre-restart-position` | `deliveredOrGap` | After a restart, the new term's process starts at the position the old one had reached before the restart with the checkpoint's context state, so it skips the sources between its checkpoint and that position, and a registration it had applied there is lost. |
| `forced-restart-keeps-pre-stop-position` | `deliveredOrGap` | After a restore stops the owner, the forced restart's process and its rebuild start at the pre-stop position rather than at or before the checkpoint, so a source above the checkpoint whose copies were lost is skipped. |
| `restart-keeps-old-term` | `rolledBackOwnerStoresNothing` | A restart takes the owner's term again rather than a term above every fence. A restore that keeps the restart's mailbox fence and returns ENVOY_NOTIFICATIONS to before the restart then leaves a copy fence of the owner's term in force, so the owner goes on storing markers. Its counterexample is the path of `restoredCopyFenceTest`. |
| `marks-only-applied-contexts` | `deliveredOrGap` | After a restore of ENVOY_NOTIFICATIONS, fan-out stores `stream_replaced` markers only for the contexts it had applied, so a context whose registration committed before the restore and that fan-out applies after it, in the rebuild, gets no marker. Its counterexample is the path of `notificationsOnlyPathTest`: the restore loses a B message that only N accepts, before fan-out applies N's registration, and B gets no gap. |
| `affected-by-landing-position` | `deliveredOrGap` | Fan-out judges a context affected by the position its registration record lands at rather than by whether its head held a value at the restore, so a registration whose record a restore of ENVOY_NOTIFICATIONS alone lost, and the source landed again above `restored_through`, gets no marker. |
| `registration-not-landed-again` | `deliveredOrGap` | After a restore of ENVOY_NOTIFICATIONS alone, the source does not land a lost context record again, so fan-out never applies a registration committed before the restore and copies nothing to its context. |
| `affected-by-replacing-registration` | `deliveredOrGap` | Fan-out judges a context affected by the revision of the registration it applies rather than by whether its head held a value at the restore. Its counterexample is the path of `replacedRegistrationTest`: the restore loses N's registration and a B message that only N accepts, the library registers N again before the source lands N's records, and fan-out applies only the replacement, whose revision is above `context_records_through`, so B gets no gap. |
| `watermark-of-registration-alone` | `deliveredOrGap` | At a change of scope, N's first watermark is its registration's alone rather than the older of its registration's and O's, so N's merged view passes a copy of O's that expired unread with no `retention` gap. |
| `freshness-by-landing-time` | `latePassDecidesNothing` | A pass decides for a repository source by the epoch it landed in rather than by the epoch of the newest record it covered, so a pass that read its names more than 60 seconds before the source decides for it. Its counterexample is the path of `latePassTest`: the run's first pass, which covers only the set in force's pass, decides for G2 in its own epoch. |
| `copy-with-notification-chain-fields` | `passChainsDecode` | The writer stores a pass's copy in ENVOY_CONTROL with ENVOY_NOTIFICATIONS' chain field: its `predecessor_seq` names the pass subject's last record there, not the copy before it, so catch-up's walk over the copies breaks at the second copy. |
| `covered-pair-changed-on-copy` | `copyMatchesPass` | The writer stores a pass's copy with the clock's epoch as its covered pair rather than the pass's, so a witness passes against a copy whose pass decides differently. |
| `copied-pass-index-under-new-identity` | `noPassOfEarlierIdentityDecides` | After a restore of ENVOY_NOTIFICATIONS, a pass that names the earlier identity, whose index names positions of the stream before the restore, decides for a source read under the new identity; its counterexample is the path of `restoredPassDecidesNothingTest`, where the restore keeps P2, which decides G1 at once. |
| `copy-into-restored-stream` | `passChainsDecode` | A restore of ENVOY_NOTIFICATIONS that meets the owner's pass in flight leaves the owner running, so the pass whose copy ENVOY_CONTROL stores lands in the restored stream with the `predecessor_seq` of the stream before the restore; its counterexample is the path of `restoredLeadTest`, where the restore loses P2 and the pass lands at P2's sequence, naming it. |
| `rebuild-stores-held-copy` | `copiesOnce` | The rebuild after a restore stores again a copy or marker whose id the restored mailbox stream still holds within its duplicate window, which nats-server drops as a duplicate. |
| `rebuild-commit-past-unstored-write` | `rebuildProgressStored` | A commit during the rebuild stores as its progress the source the rebuild handles next, whose copies and markers are not stored yet, so the partition's next owner would resume past them. |
| `rebuild-skips-registration-marker` | `markerBeforeRebuildComplete` | The rebuild writes its `rebuild_complete` markers with no registration marker before them, so a context registered from the start, whose registration has no record and so no marker of its own, gets a `rebuild_complete` with no marker of its pair after the rebuild's last rebuilt copy. |
| `end-phase-marker-with-gap-markers` | `markerBeforeRebuildComplete` | The rebuild stores its end-phase registration markers with the restore's `stream_replaced` markers, before the copies it rebuilds, so no marker of the pair stands after the rebuild's last rebuilt copy before `rebuild_complete`. |
| `one-id-for-both-places` | `markerBeforeRebuildComplete` | The end-phase marker takes the tag of a marker's own place, so in a rebuild after a restore of ENVOY_MAILBOXES it has the id of the same registration's marker that the rebuild stored at its own place, the stream drops it as a duplicate, and the `rebuild_complete` has no marker of its pair after the rebuild's last rebuilt copy. Its counterexample is the path of `bothPlacesLandTest`. |
| `split-halves-overlap` | `splitHalves` | The two `k` intervals both include their shared endpoint, so a restore there belongs to both halves. |

The `ci` simulation searches each patched model for the counterexample of its named property.
`restart-keeps-pre-restart-position` and `forced-restart-keeps-pre-stop-position` change separate branches of `restartOwner`, and `restart-keeps-old-term` the term both branches take.

No fault targets two rules: the receiver's `store_loss` at a change of `mailbox_stream_id`, and N's position written at its registration.
The marker rule covers the same messages first, since every context registered before a restore gets a `stream_replaced` marker that covers them, so no planted fault can show either rule failing.
Both stay because the native delivery design states them: the library writes a context's position "from its registration on", and a context whose `mailbox_stream_id` is no longer current "reports a `stream_replaced` gap"; without the second rule the model would write N's position under the new identity, which the design forbids.

No fault targets a third rule either: a new `mailbox_stream_id` voids a context's watermark.
The model's watermark is a clock epoch alone, with no `accounted_seq`, and the clock ticks once.
A watermark as new as the clock comes from a read that ended after the tick and passed every copy of its view stored before the tick, the only copies that can expire, and each copy that the view gains at a new identity was handled by its own mailbox's context, below that context's floor, or has a twin in the reader's own mailbox, above its activation point.
So a client that kept its old watermark across a new identity would report every gap the rule reports, and no planted fault can show the rule failing; it stays because the design states it.
The `ci` simulation of the `restore` and `restartRestore` profiles with that change finds no counterexample.

## Controls

A control is a patch under [`controls/`](controls/) that puts a wrong rule into the model.
Its first lines name the rule and give, each on its own line indented two spaces, the command of each scenario run it must fail.
Apply it with `git apply` at the repository root, run each command with the pinned Quint, and see `failed`; then take it out with `git apply -R`.
No manifest row runs a control.

| Control | What it breaks | Scenario runs it fails |
| --- | --- | --- |
| `rebuild-complete-before-through` | The rebuild ends at the source the owner had reached, or at the forced restart's checkpoint, not at Through, so fan-out stores `rebuild_complete` before it copies every source up to Through. | `markerAboveRestoreActivationTest`, `relandedRegistrationTest`, `forcedRestartTest`, `restartFanoutRestoreTest` |
| `marker-pair-at-writing-time` | The end-phase marker names the registration in force when the `rebuild_complete` is written, not the one in force at Through, so a registration committed above Through gets an end-phase marker before its own place in source order. | `replacedWhileHeldTest`, `siblingCopyBeforeRegistrationTest`, `registrationAboveBoundaryTest` |
| `pair-decided-at-boundary` | The rebuild decides, as it passes Through, that a context whose registration it cannot resolve there has no pair, so the release writes that context's `rebuild_complete` with no marker after the registration resolves, and `markerBeforeRebuildComplete` fails. | `heldUntilResolvedTest` |
| `todays-id-at-own-place` | A marker at its own place keeps today's id in a rebuild after a restore of ENVOY_MAILBOXES, so the stream drops it as a duplicate of the marker that the restore kept at or below `restored_through`. | `ownPlaceMarkerAfterRestoreTest`, `bothPlacesLandTest` |
| `end-phase-id-without-recovery-id` | The end-phase marker's id leaves out the rebuild's recovery id, so after a pair moves and comes back the third rebuild's marker has the first rebuild's id and the stream drops it. | `threeRestoresTest` |
| `end-phase-id-unchanged-on-fanout-restore` | A restore of `envoy_fanout` does not change the recovery id, so the end-phase marker of the rebuild after it has the previous rebuild's id and the stream drops it. | `fanoutAfterNotificationsTest` |

These three are controls, not planted faults.
`todays-id-at-own-place` leaves the end-phase marker intact, so the model's marker property still holds even when the duplicate window drops the marker at its own place.
The two id controls need two restores of one pair in one run, and no row explores two restores, so no row can catch them.

`repeatRestore` takes later restores while a rebuild is open: its scenario tests check that a notifications restore and a later fan-out restore keep the stored checkpoint history, but no explored row takes that profile.
The model has no path for two more rules, so they have no control here; fan-out's Go tests cover them.
No event restarts the owner or takes its partition over while a rebuild is open (see [What it leaves out](#what-it-leaves-out)), so no next owner keeps a stored boundary.
A hold starts only as the rebuild passes Through, so no session is released before the boundary is passed.

## Traces

[`TestEachOutcomeTraceDecodes`](../../../packages/envoy/modelreplay/deliverypromise/trace_test.go) runs each trace module of the model with `modelreplay.Quint`, seed `0x51a7`, 300 samples and 60 steps, and reads the ITF trace it writes through `modelreplay.ReadITF`.
A trace module starts from one profile and stops the system once a settled session holds a message with its outcome, then repeats that state, so the longest trace, which Quint writes, reached the outcome.
`restartTrace` starts from `restartRestore`, whose D1 and D2 are delivered from the start, so it stops only at a settled state after the restore, and the test checks that its trace takes the restart, the restore and a step of the rebuild, in that order, before it stops.
`forcedRestartTrace` stops only after a restore stopped the owner (`fencedOutSeen`, a variable of that module alone), a restore below the restart's mailbox fence and a settled delivery, and the test requires a second `restartOwner` after `restore`, before the rebuild.
Without `fencedOutSeen` a run reaches the other conditions with no forced restart: a restart whose copy step stored no third message installs its mailbox fence at the second, which a restore that keeps two messages keeps, and a restore that keeps every record keeps its copy fence.
The test checks that each state decodes, that the trace stops at a settled state holding the outcome and only repeats it afterwards, and that each `fate` entry names a session and a message of the decoded stream.
Install the pinned Quint tools as [Tools](../README.md#tools) says, then run `go -C packages/envoy test -count=1 -run '^TestEachOutcomeTraceDecodes$' ./modelreplay/deliverypromise` from the repository root.

## Bounds

The window holds one frame, three owner terms exist, the clock ticks at most once, and each profile's budgets cap its environment events.
A takeover takes term 2, and only the restart profiles reach term 3: the optional restart takes term 2 and the forced restart after the profile's single restore term 3.
Each fence history and the owner key's writes are bounded by takeover, the optional restart and the forced restart.
The model keeps the owner key's writes and the checkpoints' revisions only while a restore of `envoy_fanout` can still read them, and the latest activation only while a restore can, and a retired process keeps none of its fields, so no two states differ in those fields where no rule reads them.

The `ci` depth samples 10,000 runs of 40 steps at seed `0x51a7` in each row and runs each row's TLC with a 2G heap: with two workers in `delivery-promise` and with four in each other row.
The row boundaries preserve each base profile's histories, properties and fault coverage without increasing the `ci` limit.
`deep` samples 200,000 runs at a new seed each time.
