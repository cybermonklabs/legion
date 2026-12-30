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
| [`lease_log.qnt`](lease_log.qnt) | | The lease key, the rest of the lease bucket (admission records, the keys of each generation, the stamp and the bucket's stream sequence), the mailbox subject with its markers, notices and dead-letter records, the parties outside Envoy (the generation object with its token, which each write of the object replaces), the history the properties read, and each lease action's outcome. Later corpora add their keys and steps over these variables. |
| [`lease_replica.qnt`](lease_replica.qnt) | | A replica's views: whether it serves, a paused expiry decision, a private prefix continuation, an attempt that started under an older generation, the move helpers (each with its serving stamp, the object token it read and the revision of the moving stamp it acknowledged under), and whether recovery holds admission. |
| [`lease_activation.qnt`](lease_activation.qnt) | `activationStep` | Prepare, quiescence as one predicate on the Activating record (no legacy write of the role after boundary `B`, which closing the listener's legacy gate establishes), the commit, which takes the frozen legacy holder at count 0 of the current generation (no holder change, above every legacy epoch) and leaves the role on the listener side with legacy conservatism in force, the deadline and the abort, and legacy claims while the role has no lease. |
| [`lease_claims.qnt`](lease_claims.qnt) | `claimStep`, `fenceStep` | Claims, releases, hand-back marks, reaps and adapter cuts, each one holder/epoch compare-and-set that keeps every project's evidence; the destinations' fence on the lease pair. |
| [`lease_generation.qnt`](lease_generation.qnt) | `generationStep` | The start, which serves only when the object's and the bucket's stamps agree and otherwise raises the generation above every generation the bucket's keys name; the move (moving stamp, copy from the highest complete generation, complete key, each helper's serving stamp under its own attempt's nonce, put by a compare-and-set on the moving stamp, and the object's serving write by a Replace of the copy the helper read, which an outside write turns into a conflict), a late helper's stamp under the same compare-and-set, and a resumed move, which finds its generation's complete key, copies nothing and serves that generation's lease key; after a recreation, a move with no complete source is a recovery, which rebuilds the vacant lease when the streams prove an earlier one (a copy, an expiry's marker or a dead letter that names the holder, but no loss's marker) and writes no lease otherwise; an outside writer's rollback of the object; the bucket recreated or restored; an attempt that compares with the stamp that won the object's compare-and-set and writes and answers only after a stamp read as new as its write. |
| [`lease_receipts.qnt`](lease_receipts.qnt) | `sendStep`, `receiptStep` | Sends that complete at once, sends that stop once their copy is stored (an accepting record, no index key and no answer) and are completed later, sends whose atomic publication answers a duplicate error while the stream holds no copy (an accepting record that names none), the old-record end of a send that the stream holds no copy of, which records its loss as owed whatever holds the project's slot, the lease that each new admission record writes again (so an expiry that read it before gives up), sends that a move answers unavailable, and handled receipts: holder and pair, the token's project, a pending refusal, the leader-stored prefix, one compare-and-set. A refused receipt names its cause (`other_holder`, `other_pair` or `not_owed`), and a success names its position and whether it earns delivery credit. |
| [`lease_expiry.qnt`](lease_expiry.qnt) | `expiryStep`, `settleStep` | Expiry of the first undecided copy past its deadline (at once, or paused before its compare-and-set), once its send is completed, which raises only the floor and freezes the read state in the pending slot; the marker and the notice, which are messages and raise no lease revision, and the slot's clear, which the pending-notice pass makes while the role serves (a decision whose marker is already stored under its stable id writes no second one); a crash; a file-store restart. |
| [`lease_refusal.qnt`](lease_refusal.qnt) | `refusalStep` | The recipient refusal: its install, then its dead-letter record, its position move, its `recipient_refused` notice and the slot's clear, in that order, while the role serves. A handled receipt for the refused copy or a later one answers retry while the refusal holds the slot, after the move too; once the slot clears, the refused copy's receipt answers canonical success with no write. |
| [`lease_retention.qnt`](lease_retention.qnt) | `ageStep`, `retentionStep` | Ages past the deadline and the compaction lag, the sweep of handled copies, the purge of a settled admission record (a record stays while it owes its decision), the end of the 72 hours in which a finished record that a move left in an earlier generation still answers, compaction of the oldest contiguous eligible prefix of a project's copies and their markers under one descriptor before any delete (so a descriptor ends at the trailing marker of its last eligible copy), the anchor (the last stored record of each role mailbox subject), and the host's report of a range identity. |
| [`lease_delivery.qnt`](lease_delivery.qnt) | `deliveryStep` | Delivery to the host in stored order: data, or a gap once its evidence is stored; a copy whose decision is owed is a gap too. |
| [`lease_recovery.qnt`](lease_recovery.qnt) | `recoveryStep`, `owedStep` | The stream restored below old messages, the lease bucket recreated empty or restored with the stream (the host's positions clamped to the recovered tail), each a move that advances the generation object. While admission waits, class by class and within a class in the service's order: a pending decision whose copy is gone keeps its reason and nonce and gets one lost marker of the current history that its slot and its record name (so a refusal's move passes that marker), or keeps its own sequence where its project still holds an undecided copy, which no marker may pass; each record keeps the decision that it holds or that a stored marker, dead letter or sender notice no older than its send names, with the same evidence, and owes it while a write of it is missing, and a record whose copy is gone and that nothing names is ended lost; orphans are rebuilt with unknown read state and looked at in the same way. The role serves once no class has work. Then each owed decision goes back into its project's free slot, behind the earlier unread copies, for the pending-notice pass to finish. A retry answers from the record, and is decided fresh where record and copy were both lost. A write that leaves a decision owed writes the lease again, and a record that the recovery rebuilt counts as answered from the recovery's end. |
| [`lease_inputs.qnt`](lease_inputs.qnt) | `inputStep`, `exposureStep` | Native input claims with `E`, `K` and `O`, native admission, a join, a local stop, the owner clear, the authorized-cancellation receipt, legacy conservatism ended only after the lease records the closed gate, again on a lease that a rollback brought back, and `L` is captured, which raises `E` and `K` to at least `L`, and a rollback to a pre-claim lease. |
| [`lease_scan.qnt`](lease_scan.qnt) | `scanStep` | A receipt's private prefix continuation, one stored message of its project a page, restarted only by its own project's change or a new stream history. The page that finds no message left before the target commits the receipt. |
| [`lease_forward.qnt`](lease_forward.qnt) | `forwardStep` | The forwards of a role with no lease and their generation's forward record: each forward settles once, on its own copy or on another writer's under its id, by its execution or by a move after its commit; evidence of another action settles nothing. A legacy-form forward is counted while it is open, and another writer's copy that settles it raises the barrier; the switch to the prefixed id form waits for a count of zero, and a prefixed forward changes neither. |
| [`lease_control_state.qnt`](lease_control_state.qnt) | | The state of the CONTROL operations and their ten safety properties, each a pure definition over the state and the serving generation that its caller passes. It imports nothing, so another model can take both without this one's steps. |
| [`lease_control.qnt`](lease_control.qnt) | `controlStep` | The CONTROL operations of a role with no lease, for two ids in at most three generations: the one-shot dispatch and start claims, the opaque act of the executor that won the start, its real result, a lost answer, a clearing reset, an activation that closes the head, deletes the keys of the ended operations, stores its decision of each open id before its commit and applies it after, the retry of an id that it closed, and a generation move that carries the records and the committed decisions, with the lease or after its loss. An operation key counts on the head while it is stored. |
| [`lease_safety.qnt`](lease_safety.qnt) | | The safety properties of the lease, each a pure definition over the lease state that its caller passes. The composing module checks each one over its own state under the same name, and a model that composes other steps can import them without this one's. |
| [`role_epoch_lease.qnt`](role_epoch_lease.qnt) | `step` | The composing module `role_epoch_lease` and one module per focus (`role_epoch_lease_<focus>`). |

Each trace keeps one focus, chosen at its start, so that its steps reach that concern's schedules within the 30 steps that the checks simulate: `legacy` (today's claims and the destinations), `migrate`, `generation`, `receipts`, `expiry`, `refusal`, `retain`, `recover` (with recipient refusals), `inputs`, `owner` (the input-claim steps with only ageing and expiry beside them), `exposure`, `scan`, `forward` (with a move's preparation, quiescence and commit) and `control`, which starts from no operation or from one that is dispatched, started, uncertain or done.
A focus other than `legacy`, `migrate`, `forward` and `control` starts from a lease state that activation reaches: an Active lease of holder `s1`, and for `retain`, `recover`, `generation`, `inputs` and `owner` some stored history (for `inputs` and `owner`, an attempt that holds `O`, or one that replaced a running attempt and joined).

The state the Go replay compares after each step is everything that the code persists and the model describes: the lease key whole (the variable `lease`, with each slot's publication, digest, id hash, evidence stream, nonce and frozen read state, and for a refusal the original stream, holder and pair), each admission record whole and no record that the model lacks, the role mailbox with each message's time-to-live, its markers, notices and dead-letter records, the index keys, the kept prefix continuation, the forward record, and the object, the stamps and the keys of each generation.
It compares whether a step wrote the lease key with whether the model raised its revision, unless a generation move ends the step at another key or the bucket itself is lost or restored.
The replay's file store drops at a restart each copy whose stored time-to-live ran out, so what survives comes from the code's headers.
In a trace of `migrate`, and once a trace of `recover`, `inputs` or `exposure` takes a recovery, the model keeps only the generation's number, so the replay compares no object, stamp or generation key there.
It compares an index key while its record is accepting or open and its copy is stored, and not while a recovery runs, which writes the missing keys between two steps of the model.
It also compares `outcome`, the last lease action's name and answer, with the position and the delivery credit of a receipt.
`outcome` names each argument of the action, so a sampled trace and a schedule drive the code alike.
Each admission record also keeps whether its first conditional decision to return the outcome to an authorized caller has committed, independently of completion and physical reply.
The Go replay supplies concrete times that put a semantic admission purge at least 72 hours after that first answer and runs the core's settlement and purge decisions.
The model has no numeric wall clock for this horizon; the core's fake-store regressions prove refusal before the boundary and eligibility at the boundary.

At `deep`, TLC gets the [suspend mark's corpora](#suspend-marks-and-mark-reads) and today's claims, those of `role_epoch.qnt` alone. It finds the claims' four witnesses, but their search does not finish at the present bounds: after 30 minutes, at depth 9, it had 43 million states and had searched 6% of them. So it gives no result for the claims' properties and their faults, which only the samples check.
The lease's properties, witnesses and faults are only sampled there, with 200,000 samples of 40 steps, so a pass is no proof for them.
TLC could not finish a search of the lease, whose revisions, generations, tokens, nonces and activation ids rise without a limit.
Each property runs in one leg, with its faults.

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
- `everyDecisionReachesSender`: each expiry, loss and refusal has its notice stored, its slot pending, or an admission record that owes it.
- `toldDecisionNeverMadeAgain`: a send whose sender was told a decision is never decided another way, and its sender gets no second notice, also after a recovery that lost the decision from the lease bucket.
- `answeredWritesSurvive`: every write answered to its caller is in the generation a replica serves.
- `staleWritesMissCurrentGeneration`: a write applied to the current generation's lease key comes from an attempt of that generation.
- `servesOnlyACompleteGeneration`: a replica serves only under the serving stamp of a generation whose complete key the bucket holds, and whose lease key it holds while an older generation still holds one.
- `noCreditPastUndecidedCopy`: every copy at or below its project's handled position is decided.
- `noExpiryPastUndecidedCopy`: every copy at or below its project's expiry floor is decided.
- `handledRisesOnlyByReceipt`: only receipts and a refusal's second compare-and-set raise a handled position.
- `gapsKeepDurableEvidence`: a settled expiry or loss above handled progress, whose decision owes nothing, keeps a stored marker or its descriptor, and so does a settled loss whose record names no marker.
- `protectedOriginalsKept`: every copy above handled progress and outside its descriptor stays stored.
- `lossMarkersUseCurrentCoordinates`: a loss marker's GapDigest uses its own current-history sequence.
- `gapBeforeLaterMail`: an expiry or loss whose copy the current history lacks, and whose marker no handled progress passed, has that marker stored before any publication of its project that the history stored after its recovered tail; only a loss that the old-record rule decided in this history is told behind later mail, since its marker waits for its project's slot.
- `decidedCopyNeverData`: a decided copy never reaches the holder as data.
- `everyRetainedCopyHasRecord`: outside reconciliation, every retained copy has its admission record or its decision.
- `hostSeesWidenedCoverage`: a host that accepted a descriptor's range identity has received every sequence it covers.
- `retentionStaysBounded`: no eligible evidence outlives the compaction lag uncompacted.
- `continuationCompletesWithinItsPages`: a prefix continuation with no own-project or stream-identity change completes within the pages its prefix spans: one that is still open has a page left.
- `sendAnswerIsStored`: a send answered stored has its copy in the current stream history under the current generation, or the publication's current-history lost marker that stands in for that copy, or a decision, after which the copy may be removed.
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
- `forwardRecordIsExact`: the forward record counts each open legacy-form forward once, and its barrier is the last reading at which another writer's copy that settled one was seen.
- `controlActsAtMostOnce`: each CONTROL id runs its act at most once.
- `controlClaimsHaveOneWinner`: one dispatch claim and one start claim win for each admission of an id, and only a won start acts.
- `controlKnownResultReplays`: a known real result never changes, and each retry of the id answers it.
- `controlUncertainNeverRunsAgain`: a won start with no known result stays uncertain and never starts again.
- `controlOnlyTheWinnerResolves`: only a result of the executor that won the start, of its instance and attempt, resolves the id.
- `controlReuseHasNoEffect`: a request that reuses an id with another binding is refused and changes nothing.
- `controlNoStartUnderActivation`: no operation starts or acts while an activation holds the role.
- `controlHeadCountsOperations`: the head's open count and clearing reset name exactly the stored operation keys.
- `controlMoveDecidesEachOpenId`: a committed move decided each id that it found open.
- `controlClosesWhatItDecided`: a move closes only the admission of an id that it decided and committed, and no later retry of it.

A lossy recovery (a recreated or restored lease bucket, or a rollback to a pre-claim lease) erases the decisions its lease state held; the properties read the decisions it did not erase, and one that a stored marker, dead letter or notice still names is live again once a recovery keeps it.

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
- `knownDecisionKept`: a recovery keeps a decision that the lease bucket lost and another store names.
- `ownerReplaced`: an input claim replaced a different owner and kept the earlier exposure in `K`.
- `prefixedForwardStored`: a forward in the prefixed id form settled on another writer's copy.

The `run` definitions in `role_epoch.qnt` reach the witnesses of today's claims with a fixed sequence of actions, and those in [`lease_schedules.qnt`](lease_schedules.qnt) execute the six retention schedules (nine runs of Schedule 5), ICV1 to ICV8, a send whose completion comes after its deadline, an expiry that commits across another project's marker and notice, the migration from today's claims, a generation restore, the order of a recipient refusal, the receipts that wait behind one, a descriptor over a trailing marker, the end of legacy conservatism, the serving stamps of the move (a nonce per attempt, the stamp that an attempt compares with, a Replace that an outside rollback turns into a conflict, the helper of an ended move that puts no stamp back, a late stamp refused after a recreation), a resume that waits for its source, the move after a recreation with and without a retained copy, an expiry kept after a rollback to a pre-claim lease, a decision that another store names after the lease bucket lost it, an owed decision behind an unread copy, the anchor of each mailbox subject, a pending refusal above the recovered tail, the old-record end of a send whose copy never landed, a send during a move, and the forwards of a role with no lease.
A schedule is a `run` whose name ends in `Test`: Quint checks its expectations, and the Go replay takes its trace through the code's decisions.
A schedule that ends in a step the model refuses is written with `refuses`, which names the request, and the replay requires the code to refuse it too.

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
- `shared-serving-stamp`: every helper of a move puts the same serving stamp, and a late helper's put is not conditioned on the moving stamp (the compare-and-set alone refuses every late put after a recreation, so both edits are needed); `servesOnlyACompleteGeneration`.
- `source-by-key-presence`: the move's source is the highest generation with any key; `servesOnlyACompleteGeneration`.
- `generation-from-object-alone`: the move's first step takes its generation from the object alone, without the bucket's keys, and resumes a rolled-back generation; `leaseEpochNeverRepeatsOrFalls`.
- `receipt-passes-undecided-copy`: a receipt skips the stored-prefix check; `noCreditPastUndecidedCopy`.
- `expiry-moves-handled-position`: expiry raises the handled position; `handledRisesOnlyByReceipt`.
- `index-as-prefix-authority`: the prefix check reads only indexed copies; `noCreditPastUndecidedCopy`.
- `gap-marker-omitted`: the notice and the slot's clear need no marker; `gapsKeepDurableEvidence`.
- `copy-deleted-before-progress`: the purge of a replay admission deletes its original; `protectedOriginalsKept`.
- `pending-notice-overwritten`: expiry does not wait for an empty slot; `everyDecisionReachesSender`.
- `recovery-old-coordinate`: a lost record's loss marker names the old sequence; `lossMarkersUseCurrentCoordinates`.
- `recovery-serves-before-loss-marker`: reconciliation counts no evidence due for a pending expiry whose copy is gone, so it ends before that expiry's lost marker is stored; `gapBeforeLaterMail`.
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

The seven recovery faults added to the baseline:

- `recovery-passes-unmarked-loss`: a recovery takes a loss whose record names no marker for one that the project passed, and serves with no marker of it; `gapBeforeLaterMail`.
- `recovery-floor-past-unread-copy`: reconciliation raises the floor to the marker of a pending expiry past an unread copy the stream kept; `noExpiryPastUndecidedCopy`.
- `recovery-position-past-unread-copy`: a pending refusal's move passes its marker, and with it an unread copy the stream kept; `noCreditPastUndecidedCopy`.
- `recovery-decides-again`: reconciliation decides again what a stored marker, dead letter or sender notice shows decided; `toldDecisionNeverMadeAgain`.
- `owed-decision-forgotten`: reconciliation leaves a decision whose notice is missing out of its record's debts; `everyDecisionReachesSender`.
- `owed-copy-as-data`: delivery sends a copy whose decision is owed as data; `decidedCopyNeverData`.
- `owed-expiry-past-unread-copy`: an owed expiry takes its slot, and raises the floor, past an earlier unread copy; `noExpiryPastUndecidedCopy`.

The nine input-claim variants, as eleven planted faults:

- `input-claim-after-expiry`: a claim skips the committed-expiry check; `noAuthorityAfterExpiry`.
- `input-expiry-unread-over-exposure`: expiry chooses unread at or below `E`; `knownUnreadIsTrue`.
- `input-replacement-loses-uncertainty`: replacing a different `O` does not keep `K` at least `E`; `exposureCoversLiveAttempts`.
- `input-clear-wrong-attempt-a`: a clear whose attempt is not the current `O` clears it; `exposureCoversLiveAttempts`.
- `input-clear-wrong-attempt-b`: a local stop counts as cancellation proof; `cancellationProvesNoAttempt`.
- `input-clear-without-quiescence-a`: a clear accepts a timeout as proof, and the copy then expires known unread while the attempt can still commit; `knownUnreadIsTrue`.
- `input-clear-without-quiescence-b`: a cancellation accepts proof for the current `O`'s attempt alone; `cancelledNeverAdmitted`.
- `input-exclusive-slot-blocks-cancellation`: `O` is an exclusive slot while its call runs; `validClaimAuthorized`.
- `input-notice-recomputes-read-state`: the notice recomputes its read state from the lease when it is stored; `noticeKeepsFrozenReadState`.
- `input-legacy-exposure-unmarked`: conservatism ends without the captured `L` and without keeping `E` and `K` at least `L`; `knownUnreadIsTrue`.
- `input-recovery-forgets-exposure`: a rollback to a pre-claim lease leaves read states known; `knownUnreadIsTrue`.

The four recipient-refusal faults:

- `refusal-moves-position-before-record`: the position moves before the dead-letter record; `refusalPassesOnlyAfterDeadLetter`.
- `refusal-overwrites-pending-slot`: a refusal does not wait for an empty slot; `everyDecisionReachesSender`.
- `expiry-decides-pending-refusal`: expiry takes a pending refusal's slot as empty; `oneDecisionPerMessage`.
- `refusal-earns-delivery-credit`: a handled receipt credits a copy whose refusal is pending; `refusalEarnsNoCredit`.

## Suspend marks and mark reads

The suspend-mark and mark-read corpora use the same lease, mailbox, admission records, epoch history and replica value as the baseline model.
`lease_mark_log.qnt` holds the mark state, `lease_marks.qnt` the decisions, `lease_mark_safety.qnt` the safety properties, each a definition over the state that its caller passes, and `lease_mark_schedules.qnt` the schedules, the fairness and the progress properties.
A trace takes one of 10 suspend-mark or 18 mark-read scenarios: a fixed run of 24 steps, after which only the minute pass, the soft claim's one retry, view catch-up and repair go on.
In the composed model, the focus modules `role_epoch_lease_suspend` and `role_epoch_lease_markread` start one corpus each, for the samples and the Go replay.
The baseline focus list and sample draw do not include them.

[`lease_marks_finite.qnt`](lease_marks_finite.qnt) is what TLC searches.
Its module `role_epoch_lease_marks_finite` starts either corpus and takes the corpora's steps alone.
Its module `role_epoch_claims` is the model of `role_epoch.qnt` with nothing added, since `depths.<depth>.exhaustive` names one main file for all of its modules.

Quint turns a module into TLA+ only where each definition reaches it by one name, and where no local or parameter bears the name of a definition.
So the finite module imports the files of its state and not the composed model, whose `lease_control.qnt` does not translate.
A scenario's start assigns each variable itself, because the compiler rewrites a start's assignments as equations and refuses an action that the start shares with a step.
The corpora's starts and steps also initialize and preserve the independent CONTROL state.

The supplied project set belongs to the mark that stands.
It is an approved model input, not a choice of runtime entitlement authority.
Two marks of one session use different project sets, and a rewrite of the same binding and N keeps the first wake identity.
A second binding can start again at N = 1; an end of the earlier binding does not end that mark.

`suspendMarkClaims` keeps the standing mark out of the lease and epoch, permits only another session's hard takeover while it stands, and restores ordinary soft-claim and reap rules when it reads ended or confirmed absent.
The holder's own claims and releases keep the lease claim rules.
`suspendMarkWakes` checks project scope and one first wake per publication, binding and N.
The five separate faults are `soft-claim-takes-marked-holder`, `reap-takes-marked-holder`, `mark-protects-after-end`, `wake-scoped-by-other-mark` and `same-n-retry-wakes-again`.

The mark-read corpus separates admission, mailbox copy storage, the index write and the SEND compare-and-set to stored.
A mark learned before that last step therefore changes the store-time wake decision without changing the committed send answer.
Each replica can read a leader, a lagging follower, an incomplete snapshot or a deposed leader.
The marks stream can be full, missing, held by `hold.barrier`, session-held, unreconciled, undecodable or unreadable.
A repair deletes and restores the stream under a new identity; the owner writes the mark back before reconciliation finishes.

| Property | Outcome |
| --- | --- |
| `P0` | No none-waits answer while visible pre-mark mail waits; each answer uses its own fresh lease fence and at-or-above read. |
| `P1a` | A visible standing mark in the read taken at CAS-to-stored requires its wake at that step. If no read was taken, the leader view is the basis. |
| `P1b` | Visible waiting mail eventually gets its wake unless that mark ends, the mail is handled or expires, or a hard takeover takes the role. |
| `P2` | A standing mark applied before a decision protects its holder against a soft claim, reap or gone result. |
| `P3` | Withheld wake and answer work is eventually given or dropped; a drop does not excuse `P1b`. |
| `P4` | Each role-taking decision has its own landed fresh marks fence and accepted at-or-above read, even at a full bucket. |
| `P5` | A lapsed unmarked holder's soft claim proceeds under ordinary rules once its fresh fence lands after room and readability return. |

The temporal properties assume weak fairness on each replica's minute pass, view catch-up and soft-claim retry, on the end of unreadability, the owner's writeback and the restore, and on the schedule's own steps: ten terms.
`P1b` and `P3` state their formula for each message, binding and N.
The schedule phase stops at 24, retries and writebacks are bounded, wakes and debts are sets, and a minute replaces its bounded witness instead of appending to it across calls.

The six safety properties are `temporal` as `always` of a state predicate in the main and finite modules, so that TLC checks them there with the other three and the claims' exhaustive search stays as it is.
The manifest's `marks` leg at `ci`, and its `suspend-marks` and `mark-reads` legs at `deep`, check the nine properties, their sixteen faults and `minutePassSafety`.
The search ends: the correct model has 940 distinct states, at a depth of 29.
At `ci`, `exhaustive.properties` names those ten alone, so the claims are only sampled there, as without the corpora.
`minutePassSafety` is the claims' three, the lease's thirty-five and CONTROL's ten safety properties at each outer state and at each durable state that a minute pass went through, by the same definitions that the composed model checks.

`TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksItSuspendMarks` and `TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksItMarkReads` check the safety properties in Go on every state of 200 traces, that the traces reach every scenario and that each reaches its last step, and that each safety fault gives a trace that breaks its property.
TLC alone decides `P1b`, `P3`, `P5` and their faults, since a finite trace shows no liveness.
`TestTheRoleEpochCodeFollowsTheOneHolderModelSuspendMarks` and `TestTheRoleEpochCodeFollowsTheOneHolderModelMarkReads` replay up to two traces of each scenario against `rolelease`'s decisions and `jsstore.MarksReader` over NATS.
A responder in the test answers the reader's direct gets from the stored records, or from a cut of them for a lagging, deposed or incomplete view; the leader's reads, the fence puts and the full bucket are the server's.

The replay invokes the real role-service `Engine.HandleSend`, `ReconcileNoneWaits`, `ReconcileMarkLearned` and complete `Engine.Pass`, with one Engine and invocation-debt history per replica.
It compares actual owner-lane message identities, bodies, missing and extra output, and invocation debt alongside the retained full lease-world comparison.
Timed wake re-stores are expected from qualified model mail and the unchanged mapped step times; they are never learned from actual output.
Each minute transition composes the baseline marker, notice, atomic slot-clear/settlement and eligible admission-purge helpers once over the pass's initial listing and start reads.
The ordered witness retains each intermediate full lease-world state; the replay snapshots the real stores after each durable operation, including lost acknowledgements and unchanged attempts.
The Go checks apply the baseline safety properties at outer states and each witness state too.
First-answer retention is separate from copy age: the replay checks the model's horizon against the first committed authorized answer time.
The replay does not advance time to make a purge eligible.

The forward and page-bound faults:

- `prefixed-forward-changes-record`: a settlement takes a prefixed forward for a counted one; `forwardRecordIsExact`.
- `moved-forward-keeps-barrier`: a move forgets when it saw another writer's copy; `forwardRecordIsExact`.
- `receipt-scan-stays-open`: a continuation reads its last page and never commits its receipt; `continuationCompletesWithinItsPages`.

The twelve CONTROL faults:

- `control-repeat-act`: a won start acts again after its act; `controlActsAtMostOnce`.
- `control-repeat-dispatch`: a second dispatch of an id wins its claim; `controlClaimsHaveOneWinner`.
- `control-known-result-changes`: a later result replaces the known one; `controlKnownResultReplays`.
- `control-uncertain-replays-inflight`: a retry of an uncertain id answers in flight; `controlUncertainNeverRunsAgain`.
- `control-wrong-executor-result`: a result of another executor with the same instance id resolves the id; `controlOnlyTheWinnerResolves`.
- `control-owner-reuse`: a request of another owner takes the id over; `controlReuseHasNoEffect`.
- `control-start-under-activation`: an operation starts while an activation holds the role; `controlNoStartUnderActivation`.
- `control-head-forgets-open`: a start leaves the head's open count; `controlHeadCountsOperations`.
- `control-commit-leaves-open-id`: a move commits with an open id undecided; `controlMoveDecidesEachOpenId`.
- `control-decision-survives-its-close`: a decision stays after its close, so its repeat closes the retry; `controlClosesWhatItDecided`.
- `control-close-without-commit`: a decision closes its id before its move commits, or after it aborts; `controlClosesWhatItDecided`.
- `control-quiesce-beside-a-key`: a move quiesces beside an operation key whose executor still runs; `controlNoStartUnderActivation`.

## Checks

`modelHoldsAndEachFaultBreaksIt` is the tests whose names begin with [`TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksIt`](../../../packages/envoy/modelreplay/roleepoch/role_epoch_model_test.go): fourteen holding cases, one per focus, and five groups of faults.
Each holding case runs its focus module with `modelreplay.Quint` at seed `0x7348`, with 200 traces and samples of 30 steps, and checks, in Go, each property on every state of every trace, the step rule (a presence write, a renewal, a read and a hand-back mark leave each role's epoch as it was), the read rule (a commit of an effect whose pair is below the pair its request read is refused and commits nothing, whatever the destination stored) and that the traces reach the witnesses and rules that focus names; each witness and rule is named by a focus.
A group of faults applies each fault to a copy of this directory, has Quint search the fault's focus at that seed for a violation of the fault's property, stopping at the first, and requires that trace to break the property in Go.
`epochCodeAgrees` is the tests whose names begin with [`TestTheRoleEpochCodeFollowsTheOneHolderModel`](../../../packages/envoy/modelreplay/roleepoch/role_epoch_replay_test.go): the claims' replay, two groups of lease foci, four groups of schedules, and the CONTROL focus and its schedules ([`lease_control_schedules.qnt`](lease_control_schedules.qnt)), which replay the traces against the code and compare the state after each step with the model's.
All are in the go_test `//packages/envoy/modelreplay/roleepoch:roleepoch_test`, whose 39 public shard targets run the `go-tests` leg of the manifest entry's `ci` depth; the model target `//packages/envoy/modelreplay/roleepoch:formal_model_role-epoch` runs its `quint` leg, the typecheck, the Quint tests, the simulation and the planted faults, with the pinned Quint.
Install the pinned Quint tools as described in [Tools](../README.md#tools), then run from `packages/envoy`:

```sh
go test -count=1 -v -run '^(TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksIt|TestTheRoleEpochCodeFollowsTheOneHolderModel)' ./modelreplay/roleepoch/
```

The model leaves out the renewal that states no process, the time a claim's renewal lapses (a reap frees the claims of a session that no longer runs and the claims handed back), the marker purge, two listeners' clocks (one clock stands for both, which the clock condition bounds), both listener builds running together, and the write across a new creation of the bucket, which is left open.
An Envoy route's effect is recorded as committed or refused and does not change the claim; the claim's own renewal, hand-back mark and release are separate actions.
Of the baseline lease concerns it leaves out:

- Of CONTROL: the drain's transport and its slices, since one step deletes every key, maintenance operations, a clearing reset that replaces another, the disposal of an aborted move's decisions, and a full admission store. The core's own tests cover them.
- The import of a legacy role's mail after activation: a trace of `migrate` ends with the pending import descriptor that the commit writes, and no imported copy, group or coverage record exists. So the replay gives the commit a stage read that holds nothing, and it takes no commit mark, retirement or completion of a move.
- The old path that a lossy recovery reads. The replay gives the recovery one that holds nothing, and takes the steps that the recovery asks for there inside the model's step that starts it.
- The wake mark of an admission record. The replay publishes the wake and clears its mark inside the step that completes the send, so no trace holds a slot on a pending wake.
- Full stores: every write lands, so no decision waits for space.
- The pass that stores the copy of a young accepting send again: a send that stored no copy waits for its old-record end.
- A pre-empted forward id, and a move's canonical or lost decision for a forward with no copy: a move decides only a forward whose id the stream holds.
- A pending slot whose send has neither record nor copy, and a race on the atomic clear of a slot and its record: no trace reaches the first, and the clear is one step.
- The sweep watermark, and a lease value per generation: a move carries the latest lease, and a resumed move reads only the last pair granted at its generation.
- The outcome of the host's own steps, such as a native admission or a local stop, and the time a copy ages, which the replay takes as given: no decision of the core makes them.

The protocol excludes an outside rollback of the object together with a loss of the lease bucket, so a trace has at most one of them, and a bucket is recreated only while the object serves.
