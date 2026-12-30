# Way A: fan-out writes each session's mail into its mailbox

Fan-out reads the log, decides which sessions each message is for, and writes one copy for each into that session's mailbox.
The slices of the log each have one owner among fan-out's processes, and another process takes over when the owner stops.
These modules hold that protocol: the writes and their order, the takeover, the losses, the ages, the rights, and the moves of a session.
Numbers of points and rules in the comments are those of the design that the model was written from.

The form writes each copy, each session's row and the slice's place in a write of its own.
A row is written on the condition of its own key's last revision (`MODE` is `"single-own"`).

## Files

`way_a.qnt` holds the core: two fan-out processes, two sessions, two topics, the log, the mailbox stream, fan-out's store, the read service and the project's right to be read.
Each other part leaves most of that out and goes deeper into one rule; the comment at its head says what it models and what it leaves out.
`way_a_fault.qnt` holds one constant, `FAULT`, which says which planted fault a copy of the model carries.
Files that end in `_test.qnt` hold scripted runs, and files that end in `_checks.qnt` hold the start, the steps and the properties of one search.

| File | Modules |
| --- | --- |
| [`way_a.qnt`](way_a.qnt) | `wayA`, `wayASim`, `wayATwoOwnersTlc`, `wayALogCutTlc`, `wayATinyNoNumTlc`, `wayATinyRowTlc`, `wayARowLossTlc`, `wayARowLossZeroTlc`, `wayARowAgedTlc`, `wayARowAgedZeroTlc`, `wayARowAgedPubTlc`, `wayATinyTlc`, `wayATinyLossTlc`, `wayATinyLostTlc`, `wayATinyQuietTlc`, `wayATakeoverCloseTlc`, `wayALeaderLagTlc`, `wayABadEntryTlc`, `wayALogRestoreTlc`, `wayAAllMeetTlc` |
| [`way_a_behind.qnt`](way_a_behind.qnt) | `wayABehind` |
| [`way_a_behind_test.qnt`](way_a_behind_test.qnt) | `way_a_behind_test` |
| [`way_a_fault.qnt`](way_a_fault.qnt) | `waFault` |
| [`way_a_gap_checks.qnt`](way_a_gap_checks.qnt) | `way_a_gap_checks` |
| [`way_a_gap_test.qnt`](way_a_gap_test.qnt) | `way_a_gap_test` |
| [`way_a_held_checks.qnt`](way_a_held_checks.qnt) | `way_a_held_checks` |
| [`way_a_held_found_checks.qnt`](way_a_held_found_checks.qnt) | `way_a_held_found_checks` |
| [`way_a_held_test.qnt`](way_a_held_test.qnt) | `way_a_held_test` |
| [`way_a_log_restore_checks.qnt`](way_a_log_restore_checks.qnt) | `way_a_log_restore_checks` |
| [`way_a_loss.qnt`](way_a_loss.qnt) | `wayALoss`, `wayALossSim` |
| [`way_a_loss_checks.qnt`](way_a_loss_checks.qnt) | `way_a_loss_checks` |
| [`way_a_loss_test.qnt`](way_a_loss_test.qnt) | `way_a_loss_test` |
| [`way_a_lost_answers_checks.qnt`](way_a_lost_answers_checks.qnt) | `way_a_lost_answers_checks` |
| [`way_a_lost_gaps_checks.qnt`](way_a_lost_gaps_checks.qnt) | `way_a_lost_gaps_checks` |
| [`way_a_lost_places_checks.qnt`](way_a_lost_places_checks.qnt) | `way_a_lost_places_checks` |
| [`way_a_lost_records_checks.qnt`](way_a_lost_records_checks.qnt) | `way_a_lost_records_checks` |
| [`way_a_lost_repeats_checks.qnt`](way_a_lost_repeats_checks.qnt) | `way_a_lost_repeats_checks` |
| [`way_a_mailbox_restore_checks.qnt`](way_a_mailbox_restore_checks.qnt) | `way_a_mailbox_restore_checks` |
| [`way_a_marks.qnt`](way_a_marks.qnt) | `wayAMarks`, `wayAMarksSim` |
| [`way_a_marks_checks.qnt`](way_a_marks_checks.qnt) | `way_a_marks_checks` |
| [`way_a_marks_test.qnt`](way_a_marks_test.qnt) | `way_a_marks_test` |
| [`way_a_moves.qnt`](way_a_moves.qnt) | `wayAMoves`, `wayAMovesTlc` |
| [`way_a_moves_checks.qnt`](way_a_moves_checks.qnt) | `way_a_moves_checks` |
| [`way_a_moves_shown_checks.qnt`](way_a_moves_shown_checks.qnt) | `way_a_moves_shown_checks` |
| [`way_a_moves_test.qnt`](way_a_moves_test.qnt) | `way_a_moves_test` |
| [`way_a_names.qnt`](way_a_names.qnt) | `wayANames` |
| [`way_a_names_checks.qnt`](way_a_names_checks.qnt) | `way_a_names_checks` |
| [`way_a_names_test.qnt`](way_a_names_test.qnt) | `way_a_names_test` |
| [`way_a_open_both.qnt`](way_a_open_both.qnt) | `wayAOpenBoth`, `wayAOpenBothSim`, `wayAWayCSim`, `wayAWayRetrySim`, `wayAWayRenewSim`, `wayAWayRestoreSim`, `wayAWayAllSim`, `wayAPmSim`, `wayAPmDSim`, `wayAPmhSim`, `wayAPmhDWSim`, `wayAPmhDCSim`, `wayAPmhDSim` |
| [`way_a_open_both_checks.qnt`](way_a_open_both_checks.qnt) | `way_a_open_both_checks` |
| [`way_a_open_both_found_checks.qnt`](way_a_open_both_found_checks.qnt) | `way_a_open_both_found_checks` |
| [`way_a_open_both_test.qnt`](way_a_open_both_test.qnt) | `way_a_open_both_test` |
| [`way_a_paths.qnt`](way_a_paths.qnt) | `wayAPaths`, `wayAPathsSim` |
| [`way_a_paths_checks.qnt`](way_a_paths_checks.qnt) | `way_a_paths_checks` |
| [`way_a_paths_faults_checks.qnt`](way_a_paths_faults_checks.qnt) | `way_a_paths_faults_checks` |
| [`way_a_paths_test.qnt`](way_a_paths_test.qnt) | `way_a_paths_test` |
| [`way_a_privacy_checks.qnt`](way_a_privacy_checks.qnt) | `way_a_privacy_checks` |
| [`way_a_privacy_found_checks.qnt`](way_a_privacy_found_checks.qnt) | `way_a_privacy_found_checks` |
| [`way_a_privacy_test.qnt`](way_a_privacy_test.qnt) | `way_a_privacy_test` |
| [`way_a_private_wait_checks.qnt`](way_a_private_wait_checks.qnt) | `way_a_private_wait_checks` |
| [`way_a_private_wait_tlc.qnt`](way_a_private_wait_tlc.qnt) | `way_a_private_wait_steps_tlc`, `way_a_private_wait_tlc` |
| [`way_a_quiet_log_checks.qnt`](way_a_quiet_log_checks.qnt) | `way_a_quiet_log_checks` |
| [`way_a_recovery.qnt`](way_a_recovery.qnt) | `wayARecovery` |
| [`way_a_recovery_test.qnt`](way_a_recovery_test.qnt) | `way_a_recovery_test` |
| [`way_a_refusal_checks.qnt`](way_a_refusal_checks.qnt) | `way_a_refusal_checks` |
| [`way_a_refusal_test.qnt`](way_a_refusal_test.qnt) | `way_a_refusal_test` |
| [`way_a_renewals_checks.qnt`](way_a_renewals_checks.qnt) | `way_a_renewals_checks` |
| [`way_a_row.qnt`](way_a_row.qnt) | `wayARow` |
| [`way_a_row_checks.qnt`](way_a_row_checks.qnt) | `way_a_row_checks` |
| [`way_a_row_loss_checks.qnt`](way_a_row_loss_checks.qnt) | `way_a_row_loss_checks` |
| [`way_a_row_loss_test.qnt`](way_a_row_loss_test.qnt) | `way_a_row_loss_test` |
| [`way_a_row_test.qnt`](way_a_row_test.qnt) | `way_a_row_test` |
| [`way_a_runs.qnt`](way_a_runs.qnt) | `wayARuns` |
| [`way_a_sign_checks.qnt`](way_a_sign_checks.qnt) | `way_a_sign_checks` |
| [`way_a_sign_test.qnt`](way_a_sign_test.qnt) | `way_a_sign_test` |
| [`way_a_stays.qnt`](way_a_stays.qnt) | `wayAStays` |
| [`way_a_stays_test.qnt`](way_a_stays_test.qnt) | `way_a_stays_test` |
| [`way_a_takeover_checks.qnt`](way_a_takeover_checks.qnt) | `way_a_takeover_checks` |
| [`way_a_takeover_found_checks.qnt`](way_a_takeover_found_checks.qnt) | `way_a_takeover_found_checks` |
| [`way_a_takeover_test.qnt`](way_a_takeover_test.qnt) | `way_a_takeover_test` |
| [`way_a_tiny_lost_checks.qnt`](way_a_tiny_lost_checks.qnt) | `way_a_tiny_lost_checks` |
| [`way_a_tiny_lost_test.qnt`](way_a_tiny_lost_test.qnt) | `way_a_tiny_lost_test` |
| [`way_a_variant_checks.qnt`](way_a_variant_checks.qnt) | `way_a_variant_checks` |
| [`way_a_variant_test.qnt`](way_a_variant_test.qnt) | `way_a_variant_test` |
| [`way_a_way_back.qnt`](way_a_way_back.qnt) | `wayAWayBack`, `wayAWayBackSim` |
| [`way_a_way_back_checks.qnt`](way_a_way_back_checks.qnt) | `way_a_way_back_checks` |
| [`way_a_way_back_test.qnt`](way_a_way_back_test.qnt) | `way_a_way_back_test` |
| [`way_a_writes_checks.qnt`](way_a_writes_checks.qnt) | `way_a_writes_checks` |
| [`way_a_writes_test.qnt`](way_a_writes_test.qnt) | `way_a_writes_test` |
| [`way_a_written.qnt`](way_a_written.qnt) | `wayAWritten`, `wayAWrittenSim`, `wayAWrittenNear`, `wayAWrittenHangsSim`, `wayAWrittenTwoTlc`, `wayAWrittenThreeTlc`, `wayAWrittenThree480Tlc`, `wayAWrittenRuleTlc`, `wayAWrittenRule480Tlc`, `wayAWrittenShortTlc` |
| [`way_a_written_checks.qnt`](way_a_written_checks.qnt) | `way_a_written_checks` |
| [`way_a_written_hangs_test.qnt`](way_a_written_hangs_test.qnt) | `way_a_written_hangs_test` |
| [`way_a_written_test.qnt`](way_a_written_test.qnt) | `way_a_written_test` |

All of them come from one source file, cut by the names of its modules.
[`parts.json`](parts.json) records the SHA-256 of that source and of each file that came from it.

## Models

[`tests/models/manifest.json`](../manifest.json) registers each search as a model of its own, so that each has its own properties and its own time.
Each search runs on the form and must hold.

| Model | Properties | Search at `ci` | Planted faults |
| --- | --- | --- | --- |
| `way-a-takeover` | `AtLeastOnce`, `Order`, `NoGapForStoredMessage`, `NoRepeat`, `NumberCurrent`, `ChainIntact`, `MailGoesOn`, `WalkBackComplete`, `LostEndSigned`, `SignOnlyAfterLoss`, `GapEntryFirst`, `ServiceGapFirst`, `RecordKeepsGap`, `GapOnce`, `GapNotForLoss`, `LossTold` | 200 runs of 60 steps | 8 |
| `way-a-takeover-found` | `NoRepeat`, `ChainIntact`, `WalkBackComplete` | 300 runs of 60 steps | 2 |
| `way-a-refusal` | `AtLeastOnce`, `Order`, `NoGapForStoredMessage`, `NoRepeat`, `NumberCurrent`, `ChainIntact`, `MailGoesOn`, `WalkBackComplete`, `LostEndSigned`, `SignOnlyAfterLoss`, `GapEntryFirst`, `ServiceGapFirst`, `RecordKeepsGap`, `GapOnce`, `GapNotForLoss`, `LossTold` | 200 runs of 60 steps | 10 |
| `way-a-privacy` | `LiveSecrecy`, `LateCopySecrecy` | 200 runs of 60 steps | 10 |
| `way-a-privacy-found` | `LateCopySecrecy` | 200 runs of 60 steps | 1 |
| `way-a-sign` | `LostEndSigned`, `SignOnlyAfterLoss`, `GapNotForLoss` | 200 runs of 60 steps | 5 |
| `way-a-gap` | `AtLeastOnce`, `SignOnlyAfterLoss`, `GapEntryFirst`, `ServiceGapFirst`, `RecordKeepsGap`, `GapOnce`, `GapNotForLoss`, `LossTold` | 200 runs of 60 steps | 5 |
| `way-a-quiet-log` | `AtLeastOnce`, `GapNotForLoss` | 600 runs of 60 steps | 2 |
| `way-a-writes` | `AtLeastOnce`, `Order`, `NoGapForStoredMessage`, `NoRepeat`, `NumberCurrent`, `ChainIntact`, `MailGoesOn`, `WalkBackComplete`, `LostEndSigned`, `SignOnlyAfterLoss`, `GapEntryFirst`, `ServiceGapFirst`, `RecordKeepsGap`, `GapOnce`, `GapNotForLoss`, `LossTold` | 200 runs of 60 steps | 4 |
| `way-a-row-loss` | `LossTold`, `NoRepeat`, `ChainIntact` | 200 runs of 60 steps | 10 |
| `way-a-tiny-lost` | `AtLeastOnce`, `ServiceGapFirst` | 200 runs of 60 steps | 2 |
| `way-a-lost-answers` | `AtLeastOnce` | 100 runs of 60 steps | 2 |
| `way-a-lost-records` | `AtLeastOnce`, `RecordKeepsGap` | 100 runs of 60 steps | 2 |
| `way-a-lost-places` | `AtLeastOnce`, `GapEntryFirst` | 200 runs of 60 steps | 3 |
| `way-a-lost-gaps` | `AtLeastOnce`, `GapEntryFirst` | 200 runs of 60 steps | 3 |
| `way-a-lost-repeats` | `AtLeastOnce`, `GapEntryFirst` | 200 runs of 60 steps | 2 |
| `way-a-log-restore` | `AtLeastOnce`, `Order`, `NoGapForStoredMessage`, `NoRepeat`, `NumberCurrent`, `ChainIntact`, `MailGoesOn`, `WalkBackComplete`, `LostEndSigned`, `SignOnlyAfterLoss`, `GapEntryFirst`, `ServiceGapFirst`, `RecordKeepsGap`, `GapOnce`, `GapNotForLoss`, `LossTold` | 1000 runs of 60 steps | 0 |
| `way-a-mailbox-restore` | `AtLeastOnce`, `NumberCurrent` | 300 runs of 60 steps | 1 |
| `way-a-paths` | `AtLeastOnceP`, `DirectMailPrivate` | 1000 runs of 40 steps | 8 |
| `way-a-paths-faults` | `AtLeastOnceP`, `DirectMailPrivate` | 500 runs of 40 steps | 5 |
| `way-a-marks` | `MarkedNotFrozenWithMail`, `MarkedWokenForMail`, `NothingMeansHandled` | 2000 runs of 40 steps | 4 |
| `way-a-loss` | `AtLeastOnceL`, `NumberNeverLowered`, `ChainIntactL` | 2000 runs of 40 steps | 7 |
| `way-a-written` | `WrittenSecrecy` | 2000 runs of 40 steps | 8 |
| `way-a-private-wait` | `WrittenSecrecy` | 2000 runs of 40 steps | 0 |
| `way-a-way-back` | `NoTwoAgents`, `WordCovers`, `AfterEndOwn`, `AfterEndReachable` | 2000 runs of 40 steps | 17 |
| `way-a-open-both` | `NoStranded`, `BothOnlyOpen`, `ConfirmedShown`, `NamedSessionRule` | 1000 runs of 40 steps | 2 |
| `way-a-open-both-found` | `NoStranded` | 200 runs of 40 steps | 1 |
| `way-a-renewals` | `NoStranded`, `BothOnlyOpen`, `ConfirmedShown`, `NamedSessionRule`, `noOlderTarget` | 1000 runs of 40 steps | 1 |
| `way-a-variant` | `VP1`, `VP2`, `VP3` | 1000 runs of 40 steps | 4 |
| `way-a-held` | `VP1R`, `VP2R`, `VP3`, `LateWriteRepaired`, `ResignedLookKept`, `NoTakeLive` | 1000 runs of 40 steps | 10 |
| `way-a-held-found` | `VP1R` | 200 runs of 40 steps | 2 |
| `way-a-moves` | `MovedStandingCopied`, `MovedNoSilentLoss`, `NoEarlyFollowMail`, `TopicStaysEnded`, `MovedNoUnaskedCopy` | 1000 runs of 40 steps | 12 |
| `way-a-moves-shown` | `VAllShown`, `VOrder` | the start state | 9 |
| `way-a-names` | `OnePath`, `DeliveredR1`, `InheritedMailRead` | the start state | 3 |
| `way-a-row` | `RowNoSilentLoss`, `RowNoFalseGap`, `RowNoFalseSign` | the start state | 2 |
| `way-a-behind` | `BehindNoLoss`, `BehindNoRepeat`, `BehindOrder`, `BehindNoEarlyGap`, `BehindNoGapForLoss` | 5000 runs of 40 steps | 6 |
| `way-a-stays` | `BehindNoLossInStay` | whole | 2 |
| `way-a-recovery` | `RecOwedCopied`, `RecNoUnaskedCopy`, `RecListApplies`, `RecWithheld` | whole | 4 |

A search takes random orders of steps, so what it does not find is not proved absent.
A search with planted faults of its own starts where those faults show soonest, and its seed is fixed, so that each run of the target finds them again.
It names only the properties that the form holds there.
TLC searches two parts whole, `way-a-stays` and `way-a-recovery`.
Longer random searches run at the `deep` depth, on demand.

The core's searches by TLC with two sessions, and those of the moves, the hangs and the sessions that are open at once, take more than ci's five minutes, so ci runs none of them.
Their modules end in `Tlc` and stay in the files for a run by hand.

`signInAfterLossCaseTest`, a scripted run for one session, is left out: `SESSIONS` is fixed at two sessions.

## Planted faults

Each fault changes one rule of the form.
Its patch in [`faults/`](faults) sets `FAULT`.
The manifest names the scripted runs that end with the broken property, or leaves the fault to the model's search.
So each run and search passes on the form, and at least one property breaks on the fault's copy.
Where the form refuses a step that the fault takes, the run goes on only on the fault's copy.

The faults of `way-a-privacy` belong to an earlier rule for a project that becomes private: a fixed wait that covers every late copy.
`way-a-written` holds the rule that replaced it.
The faults of `way-a-loss` need a server that loses confirmed writes and keeps the store's identity, which `sync_interval: always` rules out.

| Fault | Label | Model | Property that it breaks |
| --- | --- | --- | --- |
| `after-end-nobody` | Y6 | `way-a-way-back` | `AfterEndOwn` |
| `after-end-to-h` | Y5 | `way-a-way-back` | `AfterEndOwn` |
| `age-without-time` | LE3 | `way-a-sign` | `SignOnlyAfterLoss` |
| `answer-before-passing` | K1 | `way-a-marks` | `NothingMeansHandled` |
| `answer-from-unresolved-list` | RC3 | `way-a-recovery` | `RecWithheld` |
| `answer-without-condition` | K2 | `way-a-marks` | `MarkedNotFrozenWithMail` |
| `bid-after-list` | VB2 | `way-a-tiny-lost` | `AtLeastOnce` |
| `came-with-ignored` | MV3 | `way-a-moves-shown` | `VAllShown` |
| `chain-before-write` | J2 | `way-a-variant` | `VP1` |
| `client-resend` | W6 | `way-a-privacy` | `LateCopySecrecy` |
| `copies-past-end` | MV2C | `way-a-moves-shown` | `VAllShown` |
| `count-before-passed` | Z7 | `way-a-way-back` | `WordCovers` |
| `count-direct-only` | Y4 | `way-a-way-back` | `WordCovers` |
| `count-others-only` | Z8 | `way-a-way-back` | `WordCovers` |
| `count-own-mailbox` | Y3 | `way-a-way-back` | `WordCovers` |
| `count-own-name` | Z3 | `way-a-way-back` | `WordCovers` |
| `damage-rule` | T8A | `way-a-loss` | `AtLeastOnceL` |
| `delete-before-write` | J4 | `way-a-variant` | `VP1` |
| `direct-get` | WS4 | `way-a-written` | `WrittenSecrecy` |
| `direct-predecessor-only` | S2 | `way-a-paths` | `AtLeastOnceP` |
| `done-at-write` | J7 | `way-a-variant` | `VP1` |
| `done-while-named` | J11 | `way-a-held` | `VP1R` |
| `eager-cap-list` | RC2 | `way-a-recovery` | `RecOwedCopied` |
| `empty-as-damage` | N3 | `way-a-refusal` | `MailGoesOn` |
| `end-first` | Q1 | `way-a-names` | `OnePath` |
| `end-mark-keeps-one` | LE4 | `way-a-sign` | `LostEndSigned` |
| `end-mark-stale` | LE2 | `way-a-sign` | `LostEndSigned` |
| `ended-drops-inherited` | S5 | `way-a-paths` | `AtLeastOnceP` |
| `ended-drops-own` | T3 | `way-a-paths` | `AtLeastOnceP` |
| `endless-ok` | W3 | `way-a-privacy` | `LiveSecrecy` |
| `exact-subject` | 02 | `way-a-refusal` | `ChainIntact` |
| `fanout-place` | MV1 | `way-a-moves-shown` | `VAllShown` |
| `finished-kept` | Z13 | `way-a-open-both` | `NoStranded` |
| `first-number-decides` | GA5 | `way-a-gap` | `GapNotForLoss` |
| `floor-from-earlier-stay` | SF1 | `way-a-stays` | `BehindNoLossInStay` |
| `follower-stops-at-read` | N9 | `way-a-takeover` | `NumberCurrent` |
| `from-number-raw` | MF9 | `way-a-moves` | `MovedStandingCopied` |
| `full-for-good` | F1 | `way-a-refusal` | `AtLeastOnce` |
| `gap-all-again` | GA3 | `way-a-gap` | `GapOnce` |
| `gap-names-message` | GA1 | `way-a-gap` | `SignOnlyAfterLoss` |
| `gap-not-in-row` | GA4 | `way-a-gap` | `GapOnce` |
| `gap-place-first` | GA2 | `way-a-gap` | `GapEntryFirst` |
| `gap-without-look` | MK5 | `way-a-behind` | `BehindNoGapForLoss` |
| `handover-only` | Z12 | `way-a-open-both-found` | `NoStranded` |
| `judge-by-names` | P2B | `way-a-held` | `VP2R` |
| `late-list-names` | Q3 | `way-a-names` | `InheritedMailRead` |
| `later-link-ignored` | Z14 | `way-a-open-both` | `NoStranded` |
| `later-list-no-from` | MF2 | `way-a-moves` | `MovedStandingCopied` |
| `library-takes-late` | MV3L | `way-a-moves-shown` | `VOrder` |
| `link-before-dead` | Z11 | `way-a-way-back` | `AfterEndOwn` |
| `list-carried` | WS3 | `way-a-written` | `WrittenSecrecy` |
| `list-filtered` | P1 | `way-a-paths` | `AtLeastOnceP` |
| `list-not-kept` | L1 | `way-a-refusal` | `AtLeastOnce` |
| `live-short` | W10 | `way-a-privacy` | `LiveSecrecy` |
| `log-check-at-start` | G2 | `way-a-loss` | `AtLeastOnceL` |
| `loss-count` | T8C | `way-a-loss` | `NumberNeverLowered` |
| `m-before-row` | SW4 | `way-a-writes` | `NumberCurrent` |
| `m-past-tail-read` | SW6 | `way-a-writes` | `NumberCurrent` |
| `m-past-unanswered` | SW5 | `way-a-writes` | `NumberCurrent` |
| `margin-short` | W9 | `way-a-privacy` | `LiveSecrecy` |
| `mark-not-compared` | MK3 | `way-a-behind` | `BehindNoLoss` |
| `mark-of-earlier-stay` | RS2 | `way-a-moves-shown` | `VAllShown` |
| `mark-to-read-place` | MK1 | `way-a-behind` | `BehindNoLoss` |
| `minute-only` | T8M | `way-a-loss` | `AtLeastOnceL` |
| `new-conn-keeps-list` | W7 | `way-a-privacy` | `LiveSecrecy` |
| `new-never-told` | MK4 | `way-a-behind` | `BehindNoLoss` |
| `new-no-mark` | D1 | `way-a-paths` | `AtLeastOnceP` |
| `newest-copy-decides` | MF5 | `way-a-moves` | `MovedStandingCopied` |
| `newest-list-behind` | R4 | `way-a-paths` | `AtLeastOnceP` |
| `no-barrier` | W5 | `way-a-privacy` | `LateCopySecrecy` |
| `no-end-look` | LE1 | `way-a-sign` | `LostEndSigned` |
| `no-gap` | T5 | `way-a-refusal` | `AtLeastOnce` |
| `no-line-two` | MF3 | `way-a-moves` | `MovedStandingCopied` |
| `no-log-id` | 04 | `way-a-takeover` | `AtLeastOnce` |
| `no-log-loss-value` | T8B | `way-a-loss` | `AtLeastOnceL` |
| `no-note` | Q2 | `way-a-names` | `OnePath` |
| `no-synced` | WS7 | `way-a-written` | `WrittenSecrecy` |
| `no-tail-read` | N1 | `way-a-takeover` | `NumberCurrent` |
| `no-takeover-log-check` | T8E | `way-a-loss` | `AtLeastOnceL` |
| `no-went-to` | Z10 | `way-a-way-back` | `WordCovers` |
| `no-word` | Z4 | `way-a-way-back` | `WordCovers` |
| `no-word-uncounted` | Y1 | `way-a-way-back` | `WordCovers` |
| `noindex-readable` | G0 | `way-a-refusal` | `MailGoesOn` |
| `not-there-as-damage` | G1 | `way-a-takeover` | `NoRepeat` |
| `note-first` | MF6 | `way-a-moves` | `MovedStandingCopied` |
| `old-answer-new-conn` | W1 | `way-a-privacy` | `LiveSecrecy` |
| `old-before-end` | Z2 | `way-a-way-back` | `NoTwoAgents` |
| `old-count` | WS6 | `way-a-written` | `WrittenSecrecy` |
| `old-from-receipt` | Z1 | `way-a-way-back` | `NoTwoAgents` |
| `old-identity-counts` | LI1 | `way-a-sign` | `SignOnlyAfterLoss` |
| `old-other-names` | Z5 | `way-a-way-back` | `NoTwoAgents` |
| `old-topics-always` | MF10 | `way-a-moves` | `TopicStaysEnded` |
| `older-left` | J12 | `way-a-held` | `VP1R` |
| `ongoing-not-counted` | HG2 | `way-a-written` | `WrittenSecrecy` |
| `out-unanswered` | P1N | `way-a-held` | `VP1R` |
| `out-whatever` | J10 | `way-a-held` | `VP1R` |
| `own-before-signin` | Z9 | `way-a-way-back` | `WordCovers` |
| `page-before-bid` | SV5 | `way-a-tiny-lost` | `ServiceGapFirst` |
| `pass-unreadable` | E1 | `way-a-refusal` | `AtLeastOnce` |
| `place-before-list-row` | MF12 | `way-a-moves` | `MovedNoUnaskedCopy` |
| `plain-number` | RC1 | `way-a-recovery` | `RecListApplies` |
| `read-named-mail` | P2A | `way-a-held` | `VP2R` |
| `record-first` | MV5 | `way-a-moves-shown` | `VAllShown` |
| `refusal-done` | 03 | `way-a-refusal` | `AtLeastOnce` |
| `refusal-drops-first-only` | MK6 | `way-a-behind` | `BehindNoRepeat` |
| `renewal-by-own-number` | RC4 | `way-a-recovery` | `RecOwedCopied` |
| `renewal-new-number` | Z15 | `way-a-renewals` | `noOlderTarget` |
| `renewal-time-as-copy` | RW2 | `way-a-row` | `RowNoFalseSign` |
| `replaced-left-alone` | J3 | `way-a-variant` | `VP3` |
| `row-lacks-note` | MF7 | `way-a-moves` | `NoEarlyFollowMail` |
| `row-lives-72` | RW1 | `way-a-row` | `RowNoFalseGap` |
| `row-no-condition` | SW2 | `way-a-writes` | `NumberCurrent` |
| `row-of-earlier-stay` | RS1 | `way-a-moves-shown` | `VAllShown` |
| `row-present-change` | RS3 | `way-a-moves-shown` | `VAllShown` |
| `same-identity` | T2 | `way-a-takeover` | `AtLeastOnce` |
| `servers-not-hangs` | HG1 | `way-a-written` | `WrittenSecrecy` |
| `short-follow` | N2 | `way-a-takeover` | `NumberCurrent` |
| `slice-back-by-time` | T8D | `way-a-loss` | `AtLeastOnceL` |
| `slice-place` | MVT1 | `way-a-moves-shown` | `VAllShown` |
| `stale-inclusive` | V3 | `way-a-privacy` | `LiveSecrecy` |
| `start-at-row` | MK2 | `way-a-behind` | `BehindNoLoss` |
| `start-from-record` | MF1 | `way-a-moves` | `MovedStandingCopied` |
| `start-without-compare` | K3 | `way-a-marks` | `MarkedNotFrozenWithMail` |
| `subagent-gap-number` | SF2 | `way-a-stays` | `BehindNoLossInStay` |
| `tail-no-mark` | N6 | `way-a-takeover` | `NoRepeat` |
| `takeover-by-newest-list` | MF11 | `way-a-moves` | `NoEarlyFollowMail` |
| `through-names-kept` | C1 | `way-a-paths` | `DirectMailPrivate` |
| `unchecked-direct-name` | S1 | `way-a-paths` | `AtLeastOnceP` |
| `uncounted-leads-only` | Y2 | `way-a-way-back` | `WordCovers` |
| `unversioned-delete` | J8 | `way-a-held` | `ResignedLookKept` |
| `own-list-ends-look` | J13 | `way-a-held` | `ResignedLookKept` |
| `upstream-zero` | U1 | `way-a-refusal` | `WalkBackComplete` |
| `wait-if-leads` | Z6 | `way-a-way-back` | `NoTwoAgents` |
| `wait-short` | WS1 | `way-a-written` | `WrittenSecrecy` |
| `wait-two-short` | WS5 | `way-a-written` | `WrittenSecrecy` |
| `wait-without-margin` | W2 | `way-a-privacy` | `LateCopySecrecy` |
| `word-any-identity` | MF8 | `way-a-moves` | `MovedStandingCopied` |
| `word-next-write` | MF4 | `way-a-moves` | `MovedStandingCopied` |
| `write-over-live` | J9 | `way-a-held` | `NoTakeLive` |
| `writeback-order` | WB1 | `way-a-held` | `VP1R` |
| `zero-on-named` | N4 | `way-a-refusal` | `MailGoesOn` |
| `answer-from-memory` | SV3 | `way-a-lost-answers` | `AtLeastOnce` |
| `answer-without-gap` | SV1 | `way-a-lost-answers` | `AtLeastOnce` |
| `bid-without-gap` | VB1 | `way-a-lost-places` | `AtLeastOnce` |
| `gap-known-only` | R2N | `way-a-lost-gaps` | `GapEntryFirst` |
| `gap-only-in-answer` | SV4 | `way-a-lost-records` | `RecordKeepsGap` |
| `list-before-place` | R1G | `way-a-lost-places` | `AtLeastOnce` |
| `live-copies-behind` | R1 | `way-a-paths-faults` | `AtLeastOnceP` |
| `look-only-at-start` | R2L | `way-a-lost-gaps` | `AtLeastOnce` |
| `mark-cleared-early` | R3 | `way-a-paths-faults` | `AtLeastOnceP` |
| `no-condition` | 01 | `way-a-takeover-found` | `NoRepeat` |
| `no-place-last` | R1J | `way-a-lost-places` | `AtLeastOnce` |
| `no-wait` | 10 | `way-a-privacy-found` | `LateCopySecrecy` |
| `no-wake-without-list` | M1 | `way-a-marks` | `MarkedWokenForMail` |
| `place-before-mark` | R2 | `way-a-paths-faults` | `AtLeastOnceP` |
| `raw-header` | H1 | `way-a-takeover-found` | `NoRepeat` |
| `read-before-name` | S4 | `way-a-paths-faults` | `AtLeastOnceP` |
| `renewal-no-first` | R2H | `way-a-lost-repeats` | `GapEntryFirst` |
| `repeat-own-number` | R2M | `way-a-lost-repeats` | `GapEntryFirst` |
| `resend-only` | N7 | `way-a-takeover` | `NumberCurrent` |
| `restore-keeps-memory` | 05 | `way-a-mailbox-restore` | `NumberCurrent` |
| `rule-at-gap-only` | R2F | `way-a-lost-gaps` | `AtLeastOnce` |
| `sent-again-new` | SV2 | `way-a-lost-records` | `AtLeastOnce` |
| `start-without-time` | R1F | `way-a-quiet-log` | `GapNotForLoss` |
| `time-at-first-start` | R1H | `way-a-quiet-log` | `GapNotForLoss` |
| `wait-1100` | W11 | `way-a-privacy` | `LiveSecrecy` |
| `woken-name-kept` | S3 | `way-a-paths-faults` | `DirectMailPrivate` |
| `word-copies-at-signin` | Z17 | `way-a-held-found` | `VP1R` |
| `word-own-only` | Z16 | `way-a-held-found` | `VP1R` |
| `zero-row-no-gap` | C30Z | `way-a-row-loss` | `LossTold` |
| `adopt-older-row` | C30A | `way-a-row-loss` | `LossTold` |
| `older-row-no-age-check` | C30N | `way-a-row-loss` | `LossTold` |
| `row-lost-keeps-mark` | C30K | `way-a-row-loss` | `NoRepeat` |
| `gap-hides-copy` | C30H | `way-a-row-loss` | `NoRepeat` |
| `renew-without-compare` | C30R | `way-a-row-loss` | `LossTold` |
| `copied-judged-before-b` | C30J | `way-a-row-loss` | `NoRepeat` |
| `began-by-rests-on` | C30G | `way-a-row-loss` | `LossTold` |
| `written-back-as-new` | C30W | `way-a-row-loss` | `LossTold` |
| `first-list-starts-at-zero` | C30F | `way-a-row-loss` | `LossTold` |

These faults have no target:

| Fault | Label | Why |
| --- | --- | --- |
| `batch-condition-first-only` | N8 | It changes the condition of a batch, and the form writes each copy alone. |
| `keys-without-owner-key` | T7 | It changes the condition of the write of the rows with the place, and the form writes each row on the condition of its own key. |
| `late-note` | HG3 | Two seen hangs and one unseen hang of 62 s let an old judgment live for 1,786 s, which is still inside the wait of 1,800 s. |
| `leader-since-check` | V8 | It is no fault but a stricter check that was considered: a round whose log changed its leader is read again. |
| `mark-ends-at-once` | MV4 | The old side begins at the mark, which the tool read before the end, so it delivers what the read-back no longer copies. |
| `never-ages` | WS2 | An old reading then counts until its connection ends, and every connection from before the closing ends inside the wait. |
| `own-place` | MV2 | The old side begins at or below the place that the tool read before the end, so it delivers whatever fan-out did not copy, and the host hides what it has shown. |
| `place-before-row` | SW1 | The place passes a message whose row is not stored, but the mailbox place waits for that row, so the next owner's read of the mailbox finds the copy and raises the number. |
| `place-no-owner` | SW3 | A former owner can only move the place back, and the next owner then handles messages again whose copies it finds. |
| `batch-names-before` | N5 | It changes what a batch names, and the form writes each copy alone. |
| `done-anybody` | J1 | A look then ends too early only where the replaced session signs in again, and in that start, `pmD`, the form itself breaks `VP2`. |
| `log-restore-passes-writes` | X1 | The write that lands after the restore is a copy of a former owner, and it meets the same condition on the session's last copy as a late copy at any takeover. |
| `stale-list-ok` | W4 | A new connection starts with no list, so an old list lives no longer than one login life, and the wait after a closing covers a whole login life. |
| `writeback-keeps-number` | WB2 | The order of the entries stays, and each chain still ends at the same session. |
| `running-owner-tells` | C30O | The owner that ran all along writes its session a needless notice, which no property forbids, and it loses and repeats nothing. |
| `refusal-clears-by-number` | C30D | The stored row then names no list entry, so the next owner takes it as lost and writes a needless notice, which no property forbids. |

## Run it

```bash
bazel test //tests/models:formal_model_way_a_marks
go -C tools run ./models/cmd/models run way-a-marks --depth ci
```
