# Role epoch

This model states Envoy's one-holder rule for role claims as a fencing guarantee, and the role lease that replaces today's claims.
Each role claim carries a holder epoch, a reading of one clock that only goes forward.
Only a change of holder raises it: a claim by another session, by another process of the holder's session, a claim that names no process, a claim over one that names none, and an adoption of such a claim by a process of its session.
A claim by the holder itself, a renewal, a presence write, a read and a hand-back mark keep it.
A raise takes the first clock reading above the epoch E of the record it replaces: the standing claim's, or a delete marker's, which a release and a reap leave with the claim's epoch.
A restore of an older copy of the store and a new role bucket come after a clock reading above each epoch given before them (the clock condition).
After a restore Envoy serves nothing until the raise operation has given each standing claim a raise.

Each destination (Dispatch and the daemon) keeps the highest epoch of each role, as a pair of holder generation and count: a claim of today's claims has generation 0, and a lease holder's epoch is the lease's generation and count.
Its read of Envoy's epoch for a request and its commit of the request's effect are two steps, so a claim can land between them.
The commit refuses an effect whose pair is below the stored pair or the pair the request read, and raises the stored pair in the same step.
Each Envoy route on the list of role effects commits by a conditional write on the claim it read, and refuses an effect whose epoch is below the claim's.

## The lease

The role `r1` moves to the lease `lease.<generation>.r1`, with two projects, `a` and `b`, two sessions, and a mailbox of at most ten stored messages.

| Module | Named step | What it holds |
| --- | --- | --- |
| [`lease_log.qnt`](lease_log.qnt) | | The lease key, the rest of the lease bucket (admission records, the keys of each generation, the stamp and the bucket's stream sequence), the mailbox subject with its markers, notices and dead-letter records, the parties outside Envoy, the history the properties read, and each lease action's outcome. Later corpora add their keys and steps over these variables. |
| [`lease_replica.qnt`](lease_replica.qnt) | | A replica's views: whether it serves, a paused expiry decision, a private prefix continuation, an attempt that started under an older generation, the move helpers, and whether recovery holds admission. |
| [`lease_activation.qnt`](lease_activation.qnt) | `activationStep` | Prepare, quiescence as one predicate on the Activating record (no legacy write of the role after boundary `B`, which closing the listener's legacy gate establishes), commit with the first pair above every legacy epoch, the deadline and the abort, and legacy claims while the role has no lease. |
| [`lease_claims.qnt`](lease_claims.qnt) | `claimStep`, `fenceStep` | Claims, releases, hand-back marks, reaps and adapter cuts, each one holder/epoch compare-and-set that keeps every project's evidence; the destinations' fence on the lease pair. |
| [`lease_generation.qnt`](lease_generation.qnt) | `generationStep` | The start, which serves only when the object's and the bucket's stamps agree and otherwise raises the generation above every generation the bucket's keys name; the move (moving stamp, copy from the highest complete generation, complete key, a unique serving stamp per helper, the object's serving write), and a resumed move, which finds its generation's complete key, copies nothing and serves that generation's lease key; an outside writer's rollback of the object; the bucket recreated or restored; an attempt of an older generation that writes and answers only after a stamp read as new as its write. |
| [`lease_receipts.qnt`](lease_receipts.qnt) | `sendStep`, `receiptStep` | Sends that store a copy before its index key, sends whose atomic publication answers a duplicate error, and handled receipts: holder and pair, the token's project, the leader-stored prefix, one compare-and-set. |
| [`lease_expiry.qnt`](lease_expiry.qnt) | `expiryStep`, `settleStep` | Expiry of the first undecided copy past its deadline (at once, or paused before its compare-and-set), which raises only the floor and freezes the read state in the pending slot; the marker, the notice and the slot's clear; a crash; a file-store restart. |
| [`lease_refusal.qnt`](lease_refusal.qnt) | `refusalStep` | The recipient refusal's install and its position move after the dead-letter record. |
| [`lease_retention.qnt`](lease_retention.qnt) | `ageStep`, `retentionStep` | Ages past the deadline and the compaction lag, the sweep of handled copies, the purge of a settled admission record, compaction of the oldest contiguous eligible prefix under one descriptor before any delete, the anchor, and the host's report of a range identity. |
| [`lease_delivery.qnt`](lease_delivery.qnt) | `deliveryStep` | Delivery to the host in stored order: data, or a gap once its evidence is stored. |
| [`lease_recovery.qnt`](lease_recovery.qnt) | `recoveryStep` | The stream restored below old messages, the lease bucket recreated empty or restored with the stream; while admission waits, one loss decision per unsettled record whose copy is gone, a committed pending decision kept, orphans rebuilt with unknown read state, missing markers repaired; a retry of a publication whose record and copy were both lost, decided fresh. |
| [`lease_inputs.qnt`](lease_inputs.qnt) | `inputStep`, `exposureStep` | Native input claims with `E`, `K` and `O`, native admission, a join, a local stop, the owner clear, the authorized-cancellation receipt, legacy conservatism ended only after the gate closes and `L` is captured, and a rollback to a pre-claim lease. |
| [`lease_scan.qnt`](lease_scan.qnt) | `scanStep` | A receipt's private prefix continuation, page by page, restarted only by its own project's change or a new stream history. |
| [`role_epoch_lease.qnt`](role_epoch_lease.qnt) | `step` | The composing module `role_epoch_lease` and one module per focus (`role_epoch_lease_<focus>`). |

Each trace keeps one focus, chosen at its start, so that its steps reach that concern's schedules within the 30 steps that the checks simulate: `legacy` (today's claims and the destinations), `migrate`, `generation`, `receipts`, `expiry`, `refusal`, `retain`, `recover`, `inputs`, `owner` (the input-claim owner steps alone), `exposure` and `scan`.
A focus other than `legacy` and `migrate` starts from a lease state that activation reaches: an Active lease of holder `s1`, and for `retain`, `recover`, `generation`, `inputs` and `owner` some stored history (for `inputs` and `owner`, an attempt that holds `O`, or one that replaced a running attempt and joined).

The state the Go replay compares after each step is the variable `lease` (holder, process, pair, each project's handled position, floor, `E`, `K`, `O`, pending slot and descriptor, the side, `SideSeq`, the hand-back mark, conservatism and `L`), and `outcome`, the last lease action's name and answer with the facts it decided on.

## Properties

Of today's claims:

- `noFormerHolderAfterTheNewHoldersFirstCommit`: for each role and destination, no effect of a former holder commits after the new holder's first effect committed there.
- `noFormerHolderAtAnEnvoyRouteAfterTheAnswer`: at each Envoy route on the list, no effect of a former holder commits after Envoy answered the new holder's claim.
- `epochNeverRepeatsOrFalls`: the epochs given to a role rise strictly, after a restore too, and while Envoy serves, a role's standing claim carries the latest of them.

A holder's tenure is the place of its epoch among the epochs given to its role, so the first two properties order holders by when Envoy gave each its epoch, not by the epochs a destination compares.

Of the lease:

- `leaseEpochNeverRepeatsOrFalls`: the pairs the lease grants rise strictly, after a lossy recovery too, and while a replica serves, the Active lease carries the latest.
- `firstLeaseExceedsLegacy`: the Active lease's pair is above every legacy epoch of the role.
- `oneServingSide`: the listener's legacy path and the lease never both serve the role.
- `formerHolderNeverMovesProgress`: only the current holder at the current pair moves a handled position.
- `progressOnlyForSeenProjects`: a receipt moves only a position of a project that the holder's token sees.
- `oneDecisionPerMessage`: each publication gets one decision.
- `everyDecisionReachesSender`: each expiry, loss and refusal has its notice stored or its slot pending.
- `answeredWritesSurvive`: every write answered to its caller is in the generation a replica serves.
- `staleWritesMissCurrentGeneration`: a write applied to the current generation's lease key comes from an attempt of that generation.
- `servesOnlyACompleteGeneration`: a replica serves only under the serving stamp of a generation whose complete key and lease key the bucket holds.
- `noCreditPastUndecidedCopy`: every copy at or below its project's handled position is decided.
- `handledRisesOnlyByReceipt`: only receipts and a refusal's second compare-and-set raise a handled position.
- `gapsKeepDurableEvidence`: a settled expiry or loss above handled progress keeps a stored marker or its descriptor.
- `protectedOriginalsKept`: every copy above handled progress and outside its descriptor stays stored.
- `lossMarkersUseCurrentCoordinates`: a loss marker's GapDigest uses its own current-history sequence.
- `gapBeforeLaterMail`: an expiry or loss whose copy left the current history has its marker stored before any publication of its project that the history stored after its recovered tail.
- `decidedCopyNeverData`: a decided copy never reaches the holder as data.
- `everyRetainedCopyHasRecord`: outside reconciliation, every retained copy has its admission record or its decision.
- `hostSeesWidenedCoverage`: a host that accepted a descriptor's range identity has received every sequence it covers.
- `retentionStaysBounded`: no eligible evidence outlives the compaction lag uncompacted.
- `continuationCompletesWithinItsPages`: a prefix continuation with no own-project or stream-identity change completes within the pages its prefix spans.
- `sendAnswerIsStored`: a send answered stored has its copy in the current stream history under the current generation.
- `refusalPassesOnlyAfterDeadLetter`: a refused copy's position passes it only after its dead-letter record.
- `refusalEarnsNoCredit`: a refused copy earns no delivery credit.
- `noAuthorityAfterExpiry`: no input claim is authorized for a sequence that committed expiry covers.
- `knownUnreadIsTrue`: a notice that claims known unread names a copy that no native attempt may have admitted and no legacy path showed.
- `exposureCoversLiveAttempts`: the handled position, `K` or a recovery's unknown mark covers every native attempt that may still commit, and `E` covers the current `O`'s attempt as well.
- `cancellationProvesNoAttempt`: an authorized cancellation passes a copy only when every attempt on it cannot commit.
- `cancelledNeverAdmitted`: no cancelled input is admitted.
- `validClaimAuthorized`: an otherwise-valid input claim is authorized, also while an earlier call is paused.
- `noticeKeepsFrozenReadState`: a stored notice carries exactly the classification its decision froze.
- `activationGrantsNothingUntilCommit`: an absent or Activating lease grants no holder and no epoch.

A lossy recovery (a recreated or restored lease bucket, or a rollback to a pre-claim lease) erases the decisions its lease state held; the properties read the decisions it did not erase.

Witnesses:

- `holderChanged`: a role passed from one holder to another.
- `restoredAndRaised`: the raise lifted a restored claim from an epoch below one given after the copy.
- `refusedByTheEpochItRead`: a destination still stores the former holder's epoch, the former holder's request read the new epoch from Envoy, no effect of the new epoch has committed there, and the destination refuses the former holder's effect.
- `formerHolderCommitsInsideOneRead`: the one gap the properties above allow, a former holder's effect that commits at a destination after Envoy answered the new claim, in a request that read Envoy before that claim landed and before the new holder's first effect committed there.
- `leaseMigrated`: a role passed from today's claims to an Active lease.
- `generationMovedTwice`: a replica serves after the generation moved twice.
- `senderNotified`: a sender notice of an expiry decided in the trace is stored.
- `descriptorWidened`: a descriptor widened past the range the host accepted.
- `lossMarkerStored`: a current-history loss marker is stored.
- `ownerReplaced`: an input claim replaced a different owner and kept the earlier exposure in `K`.

The `run` definitions in `role_epoch.qnt` reach the witnesses of today's claims with a fixed sequence of actions, and those in [`lease_schedules.qnt`](lease_schedules.qnt) execute the six retention schedules (three runs of Schedule 5), ICV1 to ICV8, the migration from today's claims and a generation restore.

## Planted faults

Each fault is applied alone with `git apply -p1` from the repository root, and breaks the property beside it.

The 36 baseline faults:

- `destination-skips-check`: a destination commits without comparing pairs; `noFormerHolderAfterTheNewHoldersFirstCommit`.
- `destination-keeps-stale-epoch`: a destination commits without raising its stored pair; `noFormerHolderAfterTheNewHoldersFirstCommit`.
- `recovery-without-new-generation`: a restore of the lease bucket serves with no generation step; `leaseEpochNeverRepeatsOrFalls`.
- `receipt-without-epoch-check`: a receipt skips the holder and pair check; `formerHolderNeverMovesProgress`.
- `first-lease-epoch-below-legacy`: the activation commit's first pair has generation 0; `firstLeaseExceedsLegacy`.
- `both-sides-serve-role`: the commit does not require quiescence; `oneServingSide`.
- `receipt-moves-unseen-project`: a receipt skips the token's project check; `progressOnlyForSeenProjects`.
- `expiry-outside-lease-cas`: a paused expiry commits on a revision it did not read; `oneDecisionPerMessage`.
- `pending-notice-removed-before-store`: the slot clears before its notice is stored; `everyDecisionReachesSender`.
- `answer-without-stamp-read`: an attempt answers without its stamp read; `answeredWritesSurvive`.
- `copy-before-moving-stamp`: the move copies before its moving stamp; `answeredWritesSurvive`.
- `key-without-generation`: an attempt's write targets the current generation's key; `staleWritesMissCurrentGeneration`.
- `shared-serving-stamp`: every helper of a move puts the same serving stamp; `servesOnlyACompleteGeneration`.
- `source-by-key-presence`: the move's source is the highest generation with any key; `servesOnlyACompleteGeneration`.
- `generation-from-object-alone`: the move's first step takes its generation from the object alone, without the bucket's keys, and resumes a rolled-back generation; `leaseEpochNeverRepeatsOrFalls`.
- `receipt-passes-undecided-copy`: a receipt skips the stored-prefix check; `noCreditPastUndecidedCopy`.
- `expiry-moves-handled-position`: expiry raises the handled position; `handledRisesOnlyByReceipt`.
- `index-as-prefix-authority`: the prefix check reads only indexed copies; `noCreditPastUndecidedCopy`.
- `gap-marker-omitted`: the notice and the slot's clear need no marker; `gapsKeepDurableEvidence`.
- `copy-deleted-before-progress`: the purge of a replay admission deletes its original; `protectedOriginalsKept`.
- `pending-notice-overwritten`: expiry does not wait for an empty slot; `everyDecisionReachesSender`.
- `recovery-old-coordinate`: a loss marker names the old sequence; `lossMarkersUseCurrentCoordinates`.
- `recovery-serves-before-loss-marker`: reconciliation ends before the loss markers are stored; `gapBeforeLaterMail`.
- `decided-copy-as-data`: delivery sends a decided copy as data; `decidedCopyNeverData`.
- `restart-drops-protected-copy`: a copy is stored with a TTL that lapses at its deadline; `protectedOriginalsKept`.
- `orphan-copy-skipped`: reconciliation ends with orphan copies unrecorded; `everyRetainedCopyHasRecord`.
- `pending-expiry-redecided-lost`: reconciliation decides a committed expiry lost again; `oneDecisionPerMessage`.
- `delete-before-descriptor-cas`: compaction deletes eligible copies and markers before the descriptor covers them; `gapsKeepDurableEvidence`.
- `widened-descriptor-keeps-identity`: widening keeps the old range identity; `hostSeesWidenedCoverage`.
- `descriptor-as-handled-progress`: compaction raises the handled position to the descriptor's through; `handledRisesOnlyByReceipt`.
- `lease-removal-drops-descriptor`: a release drops the descriptors; `gapsKeepDurableEvidence`.
- `compaction-never-runs`: compaction decides nothing for a vacant lease; `retentionStaysBounded`.
- `compaction-drops-pending-notice`: compaction covers a copy whose notice is pending and clears the slot; `everyDecisionReachesSender`.
- `receipt-scan-invalidated-by-other-project`: a continuation restarts on any change of the lease revision; `continuationCompletesWithinItsPages`.
- `recovery-replays-lost-answer`: a retry of a publication whose record and copy were lost gets its lost answer; `sendAnswerIsStored`.
- `atomic-duplicate-as-puback`: a duplicate error of an atomic publication counts as stored with no leader read; `sendAnswerIsStored`.

The nine input-claim variants, as eleven planted faults:

- `input-claim-after-expiry`: a claim skips the committed-expiry check; `noAuthorityAfterExpiry`.
- `input-expiry-unread-over-exposure`: expiry chooses unread at or below `E`; `knownUnreadIsTrue`.
- `input-replacement-loses-uncertainty`: replacing a different `O` does not keep `K` at least `E`; `exposureCoversLiveAttempts`.
- `input-clear-wrong-attempt-a`: a clear whose attempt is not the current `O` clears it; `exposureCoversLiveAttempts`.
- `input-clear-wrong-attempt-b`: a local stop counts as cancellation proof; `cancellationProvesNoAttempt`.
- `input-clear-without-quiescence-a`: a clear accepts a timeout as proof; `exposureCoversLiveAttempts`.
- `input-clear-without-quiescence-b`: a cancellation accepts proof for the current `O`'s attempt alone; `cancelledNeverAdmitted`.
- `input-exclusive-slot-blocks-cancellation`: `O` is an exclusive slot while its call runs; `validClaimAuthorized`.
- `input-notice-recomputes-read-state`: the notice recomputes its read state from the lease when it is stored; `noticeKeepsFrozenReadState`.
- `input-legacy-exposure-unmarked`: conservatism ends without the captured `L` and without keeping `E` at least `L`; `knownUnreadIsTrue`.
- `input-recovery-forgets-exposure`: a rollback to a pre-claim lease leaves read states known; `knownUnreadIsTrue`.

The four recipient-refusal faults:

- `refusal-moves-position-before-record`: the position moves before the dead-letter record; `refusalPassesOnlyAfterDeadLetter`.
- `refusal-overwrites-pending-slot`: a refusal does not wait for an empty slot; `everyDecisionReachesSender`.
- `expiry-decides-pending-refusal`: expiry takes a pending refusal's slot as empty; `oneDecisionPerMessage`.
- `refusal-earns-delivery-credit`: a handled receipt credits a copy whose refusal is pending; `refusalEarnsNoCredit`.

## Checks

`modelHoldsAndEachFaultBreaksIt` is [`TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksIt`](../../../packages/envoy/modelreplay/roleepoch/role_epoch_model_test.go), which runs each focus module with `modelreplay.Quint` at fixed seeds and checks, in Go, each property on every state of every trace, the step rule (a presence write, a renewal, a read and a hand-back mark leave each role's epoch as it was), the read rule (a commit of an effect whose pair is below the pair its request read is refused and commits nothing, whatever the destination stored) and that the traces reach each witness.
It applies each fault to a copy of this directory and requires a trace of the fault's focus that breaks the fault's property.
`epochCodeAgrees` is [`TestTheRoleEpochCodeFollowsTheOneHolderModel`](../../../packages/envoy/modelreplay/roleepoch/role_epoch_replay_test.go), which replays the traces against the code and compares the state after each step with the model's.
Both are in the go_test `//packages/envoy/modelreplay/roleepoch:roleepoch_test`, and the model target `//packages/envoy/modelreplay/roleepoch:formal_model_role-epoch` runs them as Go checks of this model's manifest entry, with the simulation, the runs and the planted faults, with the pinned Quint.
Install the pinned Quint tools as described in [Tools](../README.md#tools), then run from `packages/envoy`:

```sh
go test -count=1 -v -run '^(TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksIt|TestTheRoleEpochCodeFollowsTheOneHolderModel)$' ./modelreplay/roleepoch/
```

The model leaves out the renewal that states no process, the time a claim's renewal lapses (a reap frees the claims of a session that no longer runs and the claims handed back), the marker purge, two listeners' clocks (one clock stands for both, which the clock condition bounds), both listener builds running together, and the write across a new creation of the bucket, which is left open.
An Envoy route's effect is recorded as committed or refused and does not change the claim; the claim's own renewal, hand-back mark and release are separate actions.
Of the lease it leaves out the CONTROL serialization and the import, the admission records' states beyond open and decided, the wake mark, the full stores, the sweep watermark, and a lease value per generation: a move carries the latest lease, and a resumed move reads only the last pair granted at its generation.
The protocol excludes an outside rollback of the object together with a loss of the lease bucket, so a trace has at most one of them, and a bucket is recreated only while the object serves.
