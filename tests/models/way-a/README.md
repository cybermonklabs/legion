# Way A: fan-out writes each session's mail into its mailbox

Fan-out reads the log, decides which sessions each message is for, and writes one copy for each into that session's mailbox.
The slices of the log each have one owner among fan-out's processes, and another process takes over when the owner stops.
These modules hold that protocol: the writes and their order, the takeover, the losses, the ages, the rights, and the moves of a session.
Numbers of points and rules in the comments are those of the design that the model was written from.

The form writes each copy, each session's row and the slice's place in a write of its own.
A row is written on the condition of its own key's last revision (`MODE` is `"single-own"`).

## Files

`way_a.qnt` holds the core: two fan-out processes, two sessions, two topics, the log, the mailbox stream, fan-out's store, the read service and the project's right to be read.
`way_a_searches.qnt` holds the starts of its searches by hand: Quint works through every module of a file, so the core has a file of its own.
Each other part leaves most of that out and goes deeper into one rule; the comment at its head says what it models and what it leaves out.
`way_a_fault.qnt` holds one constant, `FAULT`, which says which planted fault a copy of the model carries.
Files that end in `_test.qnt` hold scripted runs, and files that end in `_checks.qnt` hold the start, the steps and the properties of one search.

| File | Modules |
| --- | --- |
| [`way_a.qnt`](way_a.qnt) | `wayA` |
| [`way_a_behind.qnt`](way_a_behind.qnt) | `wayABehind` |
| [`way_a_behind_test.qnt`](way_a_behind_test.qnt) | `way_a_behind_test` |
| [`way_a_fault.qnt`](way_a_fault.qnt) | `waFault` |
| [`way_a_gap_1_test.qnt`](way_a_gap_1_test.qnt) | `way_a_gap_1_test` |
| [`way_a_gap_2_test.qnt`](way_a_gap_2_test.qnt) | `way_a_gap_2_test` |
| [`way_a_gap_3_test.qnt`](way_a_gap_3_test.qnt) | `way_a_gap_3_test` |
| [`way_a_gap_4_test.qnt`](way_a_gap_4_test.qnt) | `way_a_gap_4_test` |
| [`way_a_gap_checks.qnt`](way_a_gap_checks.qnt) | `way_a_gap_checks` |
| [`way_a_held_1_test.qnt`](way_a_held_1_test.qnt) | `way_a_held_1_test` |
| [`way_a_held_2_test.qnt`](way_a_held_2_test.qnt) | `way_a_held_2_test` |
| [`way_a_held_3_test.qnt`](way_a_held_3_test.qnt) | `way_a_held_3_test` |
| [`way_a_held_4_test.qnt`](way_a_held_4_test.qnt) | `way_a_held_4_test` |
| [`way_a_held_5_test.qnt`](way_a_held_5_test.qnt) | `way_a_held_5_test` |
| [`way_a_held_6_test.qnt`](way_a_held_6_test.qnt) | `way_a_held_6_test` |
| [`way_a_held_7_test.qnt`](way_a_held_7_test.qnt) | `way_a_held_7_test` |
| [`way_a_held_checks.qnt`](way_a_held_checks.qnt) | `way_a_held_checks` |
| [`way_a_held_found_checks.qnt`](way_a_held_found_checks.qnt) | `way_a_held_found_checks` |
| [`way_a_held_runs.qnt`](way_a_held_runs.qnt) | `wayAHeldRuns` |
| [`way_a_list_1_test.qnt`](way_a_list_1_test.qnt) | `way_a_list_1_test` |
| [`way_a_list_2_test.qnt`](way_a_list_2_test.qnt) | `way_a_list_2_test` |
| [`way_a_list_3_test.qnt`](way_a_list_3_test.qnt) | `way_a_list_3_test` |
| [`way_a_list_4_test.qnt`](way_a_list_4_test.qnt) | `way_a_list_4_test` |
| [`way_a_list_5_test.qnt`](way_a_list_5_test.qnt) | `way_a_list_5_test` |
| [`way_a_list_6_test.qnt`](way_a_list_6_test.qnt) | `way_a_list_6_test` |
| [`way_a_list_7_test.qnt`](way_a_list_7_test.qnt) | `way_a_list_7_test` |
| [`way_a_list_checks.qnt`](way_a_list_checks.qnt) | `way_a_list_checks` |
| [`way_a_list_found_checks.qnt`](way_a_list_found_checks.qnt) | `way_a_list_found_checks` |
| [`way_a_list_runs.qnt`](way_a_list_runs.qnt) | `wayAListRuns` |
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
| [`way_a_moves.qnt`](way_a_moves.qnt) | `wayAMoves`, `wayAMovesTlc`, `wayAMovesNoRestoreTlc` |
| [`way_a_moves_1_test.qnt`](way_a_moves_1_test.qnt) | `way_a_moves_1_test` |
| [`way_a_moves_2_test.qnt`](way_a_moves_2_test.qnt) | `way_a_moves_2_test` |
| [`way_a_moves_3_test.qnt`](way_a_moves_3_test.qnt) | `way_a_moves_3_test` |
| [`way_a_moves_checks.qnt`](way_a_moves_checks.qnt) | `way_a_moves_checks` |
| [`way_a_moves_runs.qnt`](way_a_moves_runs.qnt) | `wayAMovesRuns` |
| [`way_a_moves_shown_1_test.qnt`](way_a_moves_shown_1_test.qnt) | `way_a_moves_shown_1_test` |
| [`way_a_moves_shown_2_test.qnt`](way_a_moves_shown_2_test.qnt) | `way_a_moves_shown_2_test` |
| [`way_a_moves_shown_checks.qnt`](way_a_moves_shown_checks.qnt) | `way_a_moves_shown_checks` |
| [`way_a_names.qnt`](way_a_names.qnt) | `wayANames` |
| [`way_a_names_checks.qnt`](way_a_names_checks.qnt) | `way_a_names_checks` |
| [`way_a_names_test.qnt`](way_a_names_test.qnt) | `way_a_names_test` |
| [`way_a_open_both.qnt`](way_a_open_both.qnt) | `wayAOpenBoth`, `wayAOpenBothSim`, `wayAWayCSim`, `wayAWayRetrySim`, `wayAWayRenewSim`, `wayAWayRestoreSim`, `wayAWayAllSim`, `wayAPmSim`, `wayAPmDSim`, `wayAPmhSim`, `wayAPmhDWSim`, `wayAPmhDCSim`, `wayAPmhDSim`, `wayAPlDSim` |
| [`way_a_open_both_1_test.qnt`](way_a_open_both_1_test.qnt) | `way_a_open_both_1_test` |
| [`way_a_open_both_2_test.qnt`](way_a_open_both_2_test.qnt) | `way_a_open_both_2_test` |
| [`way_a_open_both_3_test.qnt`](way_a_open_both_3_test.qnt) | `way_a_open_both_3_test` |
| [`way_a_open_both_checks.qnt`](way_a_open_both_checks.qnt) | `way_a_open_both_checks` |
| [`way_a_open_both_runs.qnt`](way_a_open_both_runs.qnt) | `wayAOpenBothRuns` |
| [`way_a_paths.qnt`](way_a_paths.qnt) | `wayAPaths`, `wayAPathsSim` |
| [`way_a_paths_checks.qnt`](way_a_paths_checks.qnt) | `way_a_paths_checks` |
| [`way_a_paths_faults_checks.qnt`](way_a_paths_faults_checks.qnt) | `way_a_paths_faults_checks` |
| [`way_a_paths_test.qnt`](way_a_paths_test.qnt) | `way_a_paths_test` |
| [`way_a_privacy_1_test.qnt`](way_a_privacy_1_test.qnt) | `way_a_privacy_1_test` |
| [`way_a_privacy_2_test.qnt`](way_a_privacy_2_test.qnt) | `way_a_privacy_2_test` |
| [`way_a_privacy_3_test.qnt`](way_a_privacy_3_test.qnt) | `way_a_privacy_3_test` |
| [`way_a_privacy_checks.qnt`](way_a_privacy_checks.qnt) | `way_a_privacy_checks` |
| [`way_a_quiet_log_checks.qnt`](way_a_quiet_log_checks.qnt) | `way_a_quiet_log_checks` |
| [`way_a_recovery.qnt`](way_a_recovery.qnt) | `wayARecovery` |
| [`way_a_recovery_test.qnt`](way_a_recovery_test.qnt) | `way_a_recovery_test` |
| [`way_a_refusal_1_test.qnt`](way_a_refusal_1_test.qnt) | `way_a_refusal_1_test` |
| [`way_a_refusal_2_test.qnt`](way_a_refusal_2_test.qnt) | `way_a_refusal_2_test` |
| [`way_a_refusal_3_test.qnt`](way_a_refusal_3_test.qnt) | `way_a_refusal_3_test` |
| [`way_a_refusal_4_test.qnt`](way_a_refusal_4_test.qnt) | `way_a_refusal_4_test` |
| [`way_a_refusal_5_test.qnt`](way_a_refusal_5_test.qnt) | `way_a_refusal_5_test` |
| [`way_a_refusal_checks.qnt`](way_a_refusal_checks.qnt) | `way_a_refusal_checks` |
| [`way_a_renewals_checks.qnt`](way_a_renewals_checks.qnt) | `way_a_renewals_checks` |
| [`way_a_renewals_test.qnt`](way_a_renewals_test.qnt) | `way_a_renewals_test` |
| [`way_a_row.qnt`](way_a_row.qnt) | `wayARow` |
| [`way_a_row_checks.qnt`](way_a_row_checks.qnt) | `way_a_row_checks` |
| [`way_a_row_loss_1_test.qnt`](way_a_row_loss_1_test.qnt) | `way_a_row_loss_1_test` |
| [`way_a_row_loss_2_test.qnt`](way_a_row_loss_2_test.qnt) | `way_a_row_loss_2_test` |
| [`way_a_row_loss_3_test.qnt`](way_a_row_loss_3_test.qnt) | `way_a_row_loss_3_test` |
| [`way_a_row_loss_4_test.qnt`](way_a_row_loss_4_test.qnt) | `way_a_row_loss_4_test` |
| [`way_a_row_loss_5_test.qnt`](way_a_row_loss_5_test.qnt) | `way_a_row_loss_5_test` |
| [`way_a_row_loss_6_test.qnt`](way_a_row_loss_6_test.qnt) | `way_a_row_loss_6_test` |
| [`way_a_row_loss_7_test.qnt`](way_a_row_loss_7_test.qnt) | `way_a_row_loss_7_test` |
| [`way_a_row_loss_checks.qnt`](way_a_row_loss_checks.qnt) | `way_a_row_loss_checks` |
| [`way_a_row_test.qnt`](way_a_row_test.qnt) | `way_a_row_test` |
| [`way_a_runs.qnt`](way_a_runs.qnt) | `wayARuns` |
| [`way_a_searches.qnt`](way_a_searches.qnt) | `wayASim`, `wayATwoOwnersTlc`, `wayALogCutTlc`, `wayATinyNoNumTlc`, `wayATinyRowTlc`, `wayARowLossTlc`, `wayARowLossZeroTlc`, `wayARowAgedTlc`, `wayARowAgedZeroTlc`, `wayARowAgedPubTlc`, `wayARowRestoredTlc`, `wayATinyTlc`, `wayATinyLossTlc`, `wayATinyLostTlc`, `wayATinyQuietTlc`, `wayATakeoverCloseTlc`, `wayALeaderLagTlc`, `wayABadEntryTlc`, `wayALogRestoreTlc`, `wayAAllMeetTlc` |
| [`way_a_sign_1_test.qnt`](way_a_sign_1_test.qnt) | `way_a_sign_1_test` |
| [`way_a_sign_2_test.qnt`](way_a_sign_2_test.qnt) | `way_a_sign_2_test` |
| [`way_a_sign_3_test.qnt`](way_a_sign_3_test.qnt) | `way_a_sign_3_test` |
| [`way_a_sign_checks.qnt`](way_a_sign_checks.qnt) | `way_a_sign_checks` |
| [`way_a_stays.qnt`](way_a_stays.qnt) | `wayAStays` |
| [`way_a_stays_test.qnt`](way_a_stays_test.qnt) | `way_a_stays_test` |
| [`way_a_takeover_1_test.qnt`](way_a_takeover_1_test.qnt) | `way_a_takeover_1_test` |
| [`way_a_takeover_2_test.qnt`](way_a_takeover_2_test.qnt) | `way_a_takeover_2_test` |
| [`way_a_takeover_3_test.qnt`](way_a_takeover_3_test.qnt) | `way_a_takeover_3_test` |
| [`way_a_takeover_4_test.qnt`](way_a_takeover_4_test.qnt) | `way_a_takeover_4_test` |
| [`way_a_takeover_checks.qnt`](way_a_takeover_checks.qnt) | `way_a_takeover_checks` |
| [`way_a_takeover_found_checks.qnt`](way_a_takeover_found_checks.qnt) | `way_a_takeover_found_checks` |
| [`way_a_tiny_loss_test.qnt`](way_a_tiny_loss_test.qnt) | `way_a_tiny_loss_test` |
| [`way_a_tiny_lost_checks.qnt`](way_a_tiny_lost_checks.qnt) | `way_a_tiny_lost_checks` |
| [`way_a_tiny_lost_test.qnt`](way_a_tiny_lost_test.qnt) | `way_a_tiny_lost_test` |
| [`way_a_variant_1_test.qnt`](way_a_variant_1_test.qnt) | `way_a_variant_1_test` |
| [`way_a_variant_2_test.qnt`](way_a_variant_2_test.qnt) | `way_a_variant_2_test` |
| [`way_a_variant_checks.qnt`](way_a_variant_checks.qnt) | `way_a_variant_checks` |
| [`way_a_variant_runs.qnt`](way_a_variant_runs.qnt) | `wayAVariantRuns` |
| [`way_a_way_back.qnt`](way_a_way_back.qnt) | `wayAWayBack`, `wayAWayBackSim` |
| [`way_a_way_back_1_test.qnt`](way_a_way_back_1_test.qnt) | `way_a_way_back_1_test` |
| [`way_a_way_back_2_test.qnt`](way_a_way_back_2_test.qnt) | `way_a_way_back_2_test` |
| [`way_a_way_back_3_test.qnt`](way_a_way_back_3_test.qnt) | `way_a_way_back_3_test` |
| [`way_a_way_back_checks.qnt`](way_a_way_back_checks.qnt) | `way_a_way_back_checks` |
| [`way_a_way_back_runs.qnt`](way_a_way_back_runs.qnt) | `wayAWayBackRuns` |
| [`way_a_writes_1_test.qnt`](way_a_writes_1_test.qnt) | `way_a_writes_1_test` |
| [`way_a_writes_2_test.qnt`](way_a_writes_2_test.qnt) | `way_a_writes_2_test` |
| [`way_a_writes_3_test.qnt`](way_a_writes_3_test.qnt) | `way_a_writes_3_test` |
| [`way_a_writes_4_test.qnt`](way_a_writes_4_test.qnt) | `way_a_writes_4_test` |
| [`way_a_writes_5_test.qnt`](way_a_writes_5_test.qnt) | `way_a_writes_5_test` |
| [`way_a_writes_checks.qnt`](way_a_writes_checks.qnt) | `way_a_writes_checks` |
| [`way_a_written.qnt`](way_a_written.qnt) | `wayAWritten`, `wayAWrittenSim` |
| [`way_a_written_checks.qnt`](way_a_written_checks.qnt) | `way_a_written_checks` |
| [`way_a_written_test.qnt`](way_a_written_test.qnt) | `way_a_written_test` |

All of them come from one source file, cut by the names of its modules.
Six test files also hold runs of their own, which [Planted faults](#planted-faults) names: `way_a_gap_1_test.qnt`, `way_a_gap_3_test.qnt`, `way_a_gap_4_test.qnt`, `way_a_row_loss_4_test.qnt`, `way_a_row_loss_5_test.qnt` and `way_a_writes_5_test.qnt`.
`way_a.qnt` and `way_a_row_loss_checks.qnt` also hold the start `rowLoss71`, which is not from the source.
`way_a_stays.qnt` and `way_a_stays_test.qnt` hold more than the source: a new cut from it would take away their numbered gaps, the copy whose answer is lost, and `NoRepeatInStay`.
[`parts.json`](parts.json) records the SHA-256 of that source, and of each file as it is here.

## Models

[`tests/models/manifest.json`](../manifest.json) registers each search as a model of its own, so that each has its own properties and its own time.
Each search runs on the form and must find no violation.
A model whose name ends in a number has one part of its family's scripted runs, and all models of a family share the search's start and properties.
Quint loads the whole core for each file and each fault, and hands it to its evaluator again for each run, so each part holds few of both.
For the same reason a model of the core has a target `types` for the typecheck beside the one for its runs and its search.

| Model | Properties | Search at `ci` | Planted faults |
| --- | --- | --- | --- |
| `way-a-takeover-1` to `way-a-takeover-4` | `AtLeastOnce`, `Order`, `NoGapForStoredMessage`, `NoRepeat`, `NumberCurrent`, `ChainIntact`, `MailGoesOn`, `WalkBackComplete`, `LostEndSigned`, `SignOnlyAfterLoss`, `GapEntryFirst`, `ServiceGapFirst`, `RecordKeepsGap`, `GapOnce`, `GapNotForLoss`, `LossTold`, `RowTakenNamesOwnList`, `CleanRowStands`, `OnlyNewOwnerTellsRowLost` | 200 runs of 60 steps for each | 8 |
| `way-a-takeover-found` | `NoRepeat`, `ChainIntact`, `WalkBackComplete` | 300 runs of 60 steps | 2 |
| `way-a-refusal-1` to `way-a-refusal-5` | `AtLeastOnce`, `Order`, `NoGapForStoredMessage`, `NoRepeat`, `NumberCurrent`, `ChainIntact`, `MailGoesOn`, `WalkBackComplete`, `LostEndSigned`, `SignOnlyAfterLoss`, `GapEntryFirst`, `ServiceGapFirst`, `RecordKeepsGap`, `GapOnce`, `GapNotForLoss`, `LossTold`, `RowTakenNamesOwnList`, `CleanRowStands`, `OnlyNewOwnerTellsRowLost` | 200 runs of 60 steps for each | 10 |
| `way-a-privacy-1` to `way-a-privacy-3` | `AtLeastOnce`, `Order`, `NoGapForStoredMessage`, `NoRepeat`, `NumberCurrent`, `ChainIntact`, `MailGoesOn`, `WalkBackComplete`, `LostEndSigned`, `SignOnlyAfterLoss`, `GapEntryFirst`, `ServiceGapFirst`, `RecordKeepsGap`, `GapOnce`, `GapNotForLoss`, `LossTold`, `LiveSecrecy`, `LateCopySecrecy` | 200 runs of 60 steps for each | 5 |
| `way-a-sign-1` to `way-a-sign-3` | `AtLeastOnce`, `Order`, `NoGapForStoredMessage`, `NoRepeat`, `NumberCurrent`, `ChainIntact`, `MailGoesOn`, `WalkBackComplete`, `LostEndSigned`, `SignOnlyAfterLoss`, `GapEntryFirst`, `ServiceGapFirst`, `RecordKeepsGap`, `GapOnce`, `GapNotForLoss`, `LossTold`, `RowTakenNamesOwnList`, `CleanRowStands`, `OnlyNewOwnerTellsRowLost` | 200 runs of 60 steps for each | 5 |
| `way-a-gap-1` to `way-a-gap-4` | `AtLeastOnce`, `Order`, `NoGapForStoredMessage`, `NoRepeat`, `NumberCurrent`, `ChainIntact`, `MailGoesOn`, `WalkBackComplete`, `LostEndSigned`, `SignOnlyAfterLoss`, `GapEntryFirst`, `ServiceGapFirst`, `RecordKeepsGap`, `GapOnce`, `GapNotForLoss`, `LossTold`, `RowTakenNamesOwnList`, `CleanRowStands`, `OnlyNewOwnerTellsRowLost` | 200 runs of 60 steps for each | 8 |
| `way-a-quiet-log` | `AtLeastOnce`, `GapNotForLoss` | 600 runs of 60 steps | 2 |
| `way-a-writes-1` to `way-a-writes-5` | `AtLeastOnce`, `Order`, `NoGapForStoredMessage`, `NoRepeat`, `NumberCurrent`, `ChainIntact`, `MailGoesOn`, `WalkBackComplete`, `LostEndSigned`, `SignOnlyAfterLoss`, `GapEntryFirst`, `ServiceGapFirst`, `RecordKeepsGap`, `GapOnce`, `GapNotForLoss`, `LossTold`, `RowTakenNamesOwnList`, `CleanRowStands`, `OnlyNewOwnerTellsRowLost` | 200 runs of 60 steps for each | 5 |
| `way-a-row-loss-1` to `way-a-row-loss-7` | `AtLeastOnce`, `Order`, `NoGapForStoredMessage`, `NoRepeat`, `MailGoesOn`, `WalkBackComplete`, `LostEndSigned`, `SignOnlyAfterLoss`, `GapEntryFirst`, `ServiceGapFirst`, `RecordKeepsGap`, `GapOnce`, `GapNotForLoss`, `LossTold`, `ChainIntact`, `RowTakenNamesOwnList`, `CleanRowStands`, `OnlyNewOwnerTellsRowLost` | 200 runs of 60 steps for each | 14 |
| `way-a-tiny-lost` | `AtLeastOnce`, `Order`, `NoGapForStoredMessage`, `NoRepeat`, `NumberCurrent`, `ChainIntact`, `MailGoesOn`, `WalkBackComplete`, `LostEndSigned`, `SignOnlyAfterLoss`, `GapEntryFirst`, `ServiceGapFirst`, `RecordKeepsGap`, `GapOnce`, `GapNotForLoss`, `LossTold`, `RowTakenNamesOwnList`, `CleanRowStands`, `OnlyNewOwnerTellsRowLost` | 200 runs of 60 steps | 4 |
| `way-a-lost-answers` | `AtLeastOnce` | 100 runs of 60 steps | 2 |
| `way-a-lost-records` | `AtLeastOnce`, `RecordKeepsGap` | 100 runs of 60 steps | 1 |
| `way-a-lost-places` | `AtLeastOnce`, `GapEntryFirst` | 200 runs of 60 steps | 2 |
| `way-a-lost-gaps` | `AtLeastOnce`, `GapEntryFirst` | 200 runs of 60 steps | 2 |
| `way-a-lost-repeats` | `AtLeastOnce`, `GapEntryFirst` | 200 runs of 60 steps | 2 |
| `way-a-log-restore` | `AtLeastOnce`, `Order`, `NoGapForStoredMessage`, `NoRepeat`, `NumberCurrent`, `ChainIntact`, `MailGoesOn`, `WalkBackComplete`, `LostEndSigned`, `SignOnlyAfterLoss`, `GapEntryFirst`, `ServiceGapFirst`, `RecordKeepsGap`, `GapOnce`, `GapNotForLoss`, `LossTold`, `RowTakenNamesOwnList`, `CleanRowStands`, `OnlyNewOwnerTellsRowLost` | 1000 runs of 60 steps | 0 |
| `way-a-mailbox-restore` | `AtLeastOnce`, `Order`, `NoGapForStoredMessage`, `NoRepeat`, `NumberCurrent`, `ChainIntact`, `MailGoesOn`, `WalkBackComplete`, `LostEndSigned`, `SignOnlyAfterLoss`, `GapEntryFirst`, `ServiceGapFirst`, `RecordKeepsGap`, `GapOnce`, `GapNotForLoss`, `LossTold`, `RowTakenNamesOwnList`, `CleanRowStands`, `OnlyNewOwnerTellsRowLost` | 600 runs of 60 steps | 0 |
| `way-a-paths` | `AtLeastOnceP`, `DirectMailPrivate` | 1000 runs of 40 steps | 8 |
| `way-a-paths-faults` | `AtLeastOnceP`, `DirectMailPrivate` | 500 runs of 40 steps | 5 |
| `way-a-loss` | `AtLeastOnceL`, `NumberNeverLowered`, `ChainIntactL` | 2000 runs of 40 steps | 7 |
| `way-a-written` | `WrittenSecrecy` | 1000 runs of 40 steps | 3 |
| `way-a-way-back-1` to `way-a-way-back-3` | `NoTwoAgents`, `WordCovers`, `AfterEndOwn`, `AfterEndReachable` | 700 runs of 40 steps for each | 17 |
| `way-a-open-both-1` to `way-a-open-both-3` | `NoStranded`, `BothOnlyOpen`, `ConfirmedShown`, `NamedSessionRule` | 400 runs of 40 steps for each | 3 |
| `way-a-renewals` | `NoStranded`, `BothOnlyOpen`, `ConfirmedShown`, `NamedSessionRule`, `noOlderTarget` | 1000 runs of 40 steps | 1 |
| `way-a-variant-1` to `way-a-variant-2` | `VP1`, `VP2`, `VP3` | 500 runs of 40 steps for each | 4 |
| `way-a-held-1` to `way-a-held-7` | `VP1R`, `VP2R`, `VP3`, `LateWriteRepaired`, `ResignedLookKept`, `NoTakeLive` | 200 runs of 40 steps for each | 11 |
| `way-a-held-found` | `VP1R` | 200 runs of 40 steps | 2 |
| `way-a-list-1` to `way-a-list-7` | `VP1R`, `VP2R`, `VP3L`, `LateWriteRepaired`, `ResignedLookKeptL`, `NoTakeLive`, `NoStrandedL`, `LateLookOpen`, `LateLeadsLive`, `FiveComes` | 200 runs of 40 steps for each | 10 |
| `way-a-list-found` | `VP1R`, `NoTakeLive` | 200 runs of 40 steps | 3 |
| `way-a-moves-1` to `way-a-moves-3` | `MovedStandingCopied`, `MovedNoSilentLoss`, `NoEarlyFollowMail`, `TopicStaysEnded`, `MovedNoUnaskedCopy`, `MovedNoRepeat` | 500 runs of 40 steps for each | 14 |
| `way-a-moves-shown-1` to `way-a-moves-shown-2` | `VAllShown`, `VOrder` | the start state for each | 9 |
| `way-a-names` | `OnePath`, `DeliveredR1`, `InheritedMailRead` | the start state | 3 |
| `way-a-row` | `RowNoSilentLoss`, `RowNoFalseGap`, `RowNoFalseSign` | the start state | 2 |
| `way-a-behind` | `BehindNoLoss`, `BehindNoRepeat`, `BehindOrder`, `BehindNoEarlyGap`, `BehindNoGapForLoss` | 5000 runs of 40 steps | 6 |
| `way-a-stays` | `BehindNoLossInStay`, `NoRepeatInStay` | whole | 3 |
| `way-a-recovery` | `RecOwedCopied`, `RecNoUnaskedCopy`, `RecListApplies`, `RecWithheld` | whole | 6 |

A search takes random orders of steps: it says "no violation in so many samples", and proves nothing.
A search with planted faults of its own starts where those faults show soonest, and its seed is fixed, so that each run of the target finds them again.
Where it names few properties, another model asks the form for the others from the same start.
`way-a-held-found` is the exception: no model asks for the other properties of the `way-a-held` models from its start, `oinitHeldD`.
The `way-a-row-loss` models leave out one property of the core, `NumberCurrent`, which some of their start states break.
A run of the `way-a-open-both` models ends early, since the log there takes five more entries (`APPEND`): the longest that a search has shown has 26 steps.
TLC searches `way-a-stays` and `way-a-recovery` whole.
Longer random searches run at the `deep` depth, on demand.

The other searches by TLC are started by hand.
The targets `//tests/models:way_a_tlc_mains_compile_core`, `_open_both` and `_others` compile each module with a start and a step to TLA+, outside the `_checks.qnt` files, since TLA+ refuses names that Quint takes.
They name the modules that only simulations start from, and fail when one of them compiles too.
The `_open_both` target runs with the larger tests: Quint writes the whole module for each main, 55 MB of JSON, so splitting the mains saves nothing.

## The two forms of the look

`wayAOpenBoth` holds two forms of the look, the record that a replaced session's mail still has to go to a successor.

The list form is the rule: the record of a look holds a list of those that have asked, in their order.
The service that keeps the mailboxes builds it, and the `way-a-list` models hold its runs and its search.
It leaves out moves and ageing, and a sign-in is one step.
The marks in its record are the model's own memory that a session was told where a name went: only `VP1R` reads them, and no program keeps them.

The first form is a simpler model: its look is not the rule, and its scripts and faults show the other rules, about marks, gaps and moves.

The start `oinitNoRecord` is for one script: there A leads to B, and B's record does not name A.
From that start the list form itself breaks `VP1R`:

```bash
quint run tests/models/way-a/way_a_open_both.qnt --main=wayAOpenBoth --init=oinitNoRecord --step=ostep --invariants VP1R --backend=rust --max-steps=40 --max-samples=1 --seed=0x3027a1
```

The service writes the names into a record before the handover, so this state comes only from records that are older than the log, after a restore of the records.
The searches from `oinitList` did not reach it in 48,000 samples of 40 steps, which is no proof.

Not covered:

- **The naming after a restore of the records**, which repairs such a record: the records' bucket then has a new identity, each session whose record is from before it is told so at its next heartbeat, and its sign-in names every session that it replaced once more.
  With it, B's sign-in would put A back into B's record.
  The `way-a-list` models have no restore of the records, so they do not show this.

- **The second look after 60 seconds**, with which a name leaves `unfinished` (the field `leaving`): neither form has it.

- **Three orders of losses:** a loss whose numbers are given again and then a recovery, the bucket falling back while copies carry a newer loss value, and a recovery while a sign stands.

- **A restore of the log that leaves a session no list:** no start of `way-a-log-restore` combines a restore with age or with a list that is written again, since its profile `logRestore` has no budget for either.
  With both, the core breaks `AtLeastOnce`: a message that no list on the log asks for any more is neither copied nor told.
  The core has neither the read service's write-back of the lists nor its gap entry after a restore, so this does not show that the design loses the message.

## Planted faults

Each fault changes one rule of the form.
Some change a second rule too, where that one alone would cover what the first leaves.
Among them, `handover-only` and `link-before-dead` also take away the word at the sign-in, `no-tail-read` also leaves out rule B, and `list-not-kept` also counts a list that is written again by its own number.
`noindex-readable` also takes upstream nats-server's answer, which is 0 where the index is lost.
The script of `handover-only` ends at its property only with both changes.
Its patch in [`faults/`](faults) sets `FAULT`.
The manifest names the scripted runs that end with the broken property, or leaves the fault to the model's search.
So each run and search passes on the form, and at least one property breaks on the fault's copy.
The runs `restoreKeepsMemoryTest`, `lookOnlyAtStartTest` and `listBeforePlaceTest` are not from the source file: a random search meets the traces of their faults too seldom.
`secondGapWhileCopyStandsTest` is not from it either: it shows that a second gap breaks `GapOnce` while the copy before it still stands.
Nor are the start `rowLoss71` and the four runs at 71 hours: `olderRowAt71CaseRowTest`, `olderRowAt72FaultRowTest`, `lateReadRowAt71CaseRowTest` and `renewedRowAt71CaseRowTest`.
Without them no run tells a limit of 71 hours from one of 72.
The last two show a list that is written again in that hour.
Where the form refuses a step that the fault takes, the run goes on only on the fault's copy.

`MovedNoUnaskedCopy` allows a copy that the gap entry of a bucket loss covers, since the new owner then takes the start place of a later list again.
Three faults break it with this exception, as their scripts show: `place-before-list-row` and `row-lacks-note` in the target `formal_model_way_a_moves_1`, and `takeover-by-newest-list` in `formal_model_way_a_moves_2`.
The manifest names `NoEarlyFollowMail` for the last two, which they break as well.

The faults of the `way-a-privacy` models belong to a rule that is not in force for a project that becomes private: a fixed wait that covers every late copy.
`way-a-written` holds the rule in force.
The faults of `way-a-loss` need a server that loses confirmed writes and keeps the store's identity, which `sync_interval: always` rules out.

| Fault | Label | Model | Property that it breaks |
| --- | --- | --- | --- |
| `adopt-older-row` | C30A | `way-a-row-loss-2` | `LossTold` |
| `after-end-nobody` | Y6 | `way-a-way-back-2` | `AfterEndOwn` |
| `after-end-to-h` | Y5 | `way-a-way-back-1` | `AfterEndOwn` |
| `age-without-time` | LE3 | `way-a-sign-3` | `SignOnlyAfterLoss` |
| `answer-from-memory` | SV3 | `way-a-lost-answers` | `AtLeastOnce` |
| `answer-from-unresolved-list` | RC3 | `way-a-recovery` | `RecWithheld` |
| `answer-without-gap` | SV1 | `way-a-lost-answers` | `AtLeastOnce` |
| `began-by-rests-on` | C30G | `way-a-row-loss-1` | `LossTold` |
| `bid-after-list` | VB2 | `way-a-tiny-lost` | `AtLeastOnce` |
| `bid-without-gap` | VB1 | `way-a-lost-places` | `AtLeastOnce` |
| `came-with-ignored` | MV3 | `way-a-moves-shown-2` | `VAllShown` |
| `chain-before-write` | J2 | `way-a-variant-2` | `VP1` |
| `client-resend` | W6 | `way-a-privacy-1` | `LateCopySecrecy` |
| `copied-judged-before-b` | C30J | `way-a-row-loss-7` | `NoRepeat` |
| `copies-past-end` | MV2C | `way-a-moves-shown-1` | `VAllShown` |
| `count-before-passed` | Z7 | `way-a-way-back-1` | `WordCovers` |
| `count-direct-only` | Y4 | `way-a-way-back-3` | `WordCovers` |
| `count-others-only` | Z8 | `way-a-way-back-3` | `WordCovers` |
| `count-own-mailbox` | Y3 | `way-a-way-back-1` | `WordCovers` |
| `count-own-name` | Z3 | `way-a-way-back-2` | `WordCovers` |
| `damage-rule` | T8A | `way-a-loss` | `AtLeastOnceL` |
| `delete-before-write` | J4 | `way-a-variant-2` | `VP1` |
| `direct-get` | WS4 | `way-a-written` | `WrittenSecrecy` |
| `direct-predecessor-only` | S2 | `way-a-paths` | `AtLeastOnceP` |
| `done-at-write` | J7 | `way-a-variant-1` | `VP1` |
| `done-while-named` | J11 | `way-a-held-2` | `VP1R` |
| `eager-cap-list` | RC2 | `way-a-recovery` | `RecOwedCopied` |
| `empty-as-damage` | N3 | `way-a-refusal-2` | `MailGoesOn` |
| `end-first` | Q1 | `way-a-names` | `OnePath` |
| `end-mark-keeps-one` | LE4 | `way-a-sign-1` | `AtLeastOnce` |
| `end-mark-stale` | LE2 | `way-a-sign-2` | `LostEndSigned` |
| `ended-drops-inherited` | S5 | `way-a-paths` | `AtLeastOnceP` |
| `ended-drops-own` | T3 | `way-a-paths` | `AtLeastOnceP` |
| `endless-ok` | W3 | `way-a-privacy-2` | `LiveSecrecy` |
| `exact-subject` | 02 | `way-a-refusal-1` | `ChainIntact` |
| `exception-signin-only` | - | `way-a-held-4` | `NoTakeLive` |
| `fanout-place` | MV1 | `way-a-moves-shown-2` | `VAllShown` |
| `finished-kept` | Z13 | `way-a-open-both-1` | `NoStranded` |
| `first-list-starts-at-zero` | C30F | `way-a-row-loss-4` | `LossTold` |
| `first-number-decides` | GA5 | `way-a-gap-4` | `GapNotForLoss` |
| `five-never` | - | `way-a-list-2` | `FiveComes` |
| `floor-from-earlier-stay` | SF1 | `way-a-stays` | `BehindNoLossInStay` |
| `follower-stops-at-read` | N9 | `way-a-takeover-1` | `NumberCurrent` |
| `from-number-raw` | MF9 | `way-a-moves-1` | `MovedStandingCopied` |
| `full-for-good` | F1 | `way-a-refusal-3` | `AtLeastOnce` |
| `gap-all-again` | GA3 | `way-a-gap-1` | `GapOnce` |
| `gap-hides-copy` | C30H | `way-a-row-loss-6` | `NoRepeat` |
| `gap-known-only` | R2N | `way-a-lost-gaps` | `GapEntryFirst` |
| `gap-loses-copy-floor` | C30L | `way-a-row-loss-7` | `NoRepeat` |
| `gap-loses-copy-floor` | C30L | `way-a-stays` | `NoRepeatInStay` |
| `gap-names-message` | GA1 | `way-a-gap-2` | `SignOnlyAfterLoss` |
| `gap-names-none` | - | `way-a-gap-1` | `ChainIntact` |
| `gap-not-in-row` | GA4 | `way-a-gap-3` | `GapOnce` |
| `gap-only-in-answer` | SV4 | `way-a-tiny-lost` | `RecordKeepsGap` |
| `gap-place-first` | GA2 | `way-a-gap-2` | `GapEntryFirst` |
| `gap-without-look` | MK5 | `way-a-behind` | `BehindNoGapForLoss` |
| `handover-only` | Z12 | `way-a-open-both-1` | `NoStranded` |
| `judge-by-names` | P2B | `way-a-held-3` | `VP2R` |
| `late-list-names` | Q3 | `way-a-names` | `InheritedMailRead` |
| `later-link-ignored` | Z14 | `way-a-open-both-2` | `NoStranded` |
| `later-list-no-from` | MF2 | `way-a-moves-3` | `MovedStandingCopied` |
| `library-takes-late` | MV3L | `way-a-moves-shown-1` | `VOrder` |
| `link-before-dead` | Z11 | `way-a-way-back-3` | `AfterEndOwn` |
| `list-before-place` | R1G | `way-a-gap-3` | `AtLeastOnce` |
| `list-carried` | WS3 | `way-a-written` | `WrittenSecrecy` |
| `list-filtered` | P1 | `way-a-paths` | `AtLeastOnceP` |
| `list-not-kept` | L1 | `way-a-refusal-2` | `AtLeastOnce` |
| `literal-old-mark-position` | RC6 | `way-a-recovery` | `RecOwedCopied` |
| `live-copies-behind` | R1 | `way-a-paths-faults` | `AtLeastOnceP` |
| `log-check-at-start` | G2 | `way-a-loss` | `AtLeastOnceL` |
| `look-done-with-write` | - | `way-a-list-7` | `LateLookOpen` |
| `look-end-silent` | - | `way-a-list-4` | `VP1R` |
| `look-ends-nowhere` | (d) | `way-a-list-4` | `LateWriteRepaired` |
| `look-only-at-start` | R2L | `way-a-gap-4` | `AtLeastOnce` |
| `loss-count` | T8C | `way-a-loss` | `NumberNeverLowered` |
| `m-before-row` | SW4 | `way-a-writes-1` | `NumberCurrent` |
| `m-past-tail-read` | SW6 | `way-a-writes-4` | `NumberCurrent` |
| `m-past-unanswered` | SW5 | `way-a-writes-3` | `NumberCurrent` |
| `mark-cleared-early` | R3 | `way-a-paths-faults` | `AtLeastOnceP` |
| `mark-not-compared` | MK3 | `way-a-behind` | `BehindNoLoss` |
| `mark-of-earlier-stay` | RS2 | `way-a-moves-shown-1` | `VAllShown` |
| `mark-to-read-place` | MK1 | `way-a-behind` | `BehindNoLoss` |
| `minute-only` | T8M | `way-a-loss` | `AtLeastOnceL` |
| `new-conn-keeps-list` | W7 | `way-a-privacy-2` | `LiveSecrecy`. Its script reaches the violation only with a wait no longer than the model's, so it does not check the wait's length. |
| `new-never-told` | MK4 | `way-a-behind` | `BehindNoLoss` |
| `new-no-mark` | D1 | `way-a-paths` | `AtLeastOnceP` |
| `newest-copy-decides` | MF5 | `way-a-moves-3` | `MovedStandingCopied` |
| `newest-list-behind` | R4 | `way-a-paths` | `AtLeastOnceP` |
| `no-barrier` | W5 | `way-a-privacy-3` | `LateCopySecrecy` |
| `no-condition` | 01 | `way-a-takeover-found` | `NoRepeat` |
| `no-end-look` | LE1 | `way-a-sign-1` | `LostEndSigned` |
| `no-gap` | T5 | `way-a-refusal-4` | `AtLeastOnce` |
| `no-line-two` | MF3 | `way-a-moves-2` | `MovedStandingCopied` |
| `no-log-id` | 04 | `way-a-takeover-2` | `AtLeastOnce` |
| `no-log-loss-value` | T8B | `way-a-loss` | `AtLeastOnceL` |
| `no-note` | Q2 | `way-a-names` | `OnePath` |
| `no-pass-on-return` | - | `way-a-list-3` | `VP3L` |
| `no-place-last` | R1J | `way-a-lost-places` | `AtLeastOnce` |
| `no-reader-record` | (f) | `way-a-list-6` | `NoStrandedL` |
| `no-synced` | WS7 | `way-a-written` | `WrittenSecrecy` |
| `no-tail-read` | N1 | `way-a-takeover-3` | `NumberCurrent` |
| `no-takeover-log-check` | T8E | `way-a-loss` | `AtLeastOnceL` |
| `no-went-to` | Z10 | `way-a-way-back-2` | `WordCovers` |
| `no-word` | Z4 | `way-a-way-back-2` | `WordCovers` |
| `no-word-uncounted` | Y1 | `way-a-way-back-1` | `WordCovers` |
| `noindex-readable` | G0 | `way-a-refusal-5` | `MailGoesOn` |
| `not-there-as-damage` | G1 | `way-a-takeover-3` | `NoRepeat` |
| `note-first` | MF6 | `way-a-moves-2` | `MovedStandingCopied` |
| `noted-one-low` | - | `way-a-tiny-lost` | `GapEntryFirst` |
| `old-answer-new-conn` | W1 | `way-a-privacy-1` | `LiveSecrecy` |
| `old-before-end` | Z2 | `way-a-way-back-2` | `NoTwoAgents` |
| `old-from-receipt` | Z1 | `way-a-way-back-1` | `NoTwoAgents` |
| `old-identity-counts` | LI1 | `way-a-sign-3` | `SignOnlyAfterLoss` |
| `old-log-copy-counts` | MR1 | `way-a-moves-2` | `MovedStandingCopied` |
| `old-other-names` | Z5 | `way-a-way-back-2` | `NoTwoAgents` |
| `old-topics-always` | MF10 | `way-a-moves-1` | `TopicStaysEnded` |
| `older-left` | J12 | `way-a-held-7` | `VP1R` |
| `older-row-at-72` | - | `way-a-row-loss-5` | `LossTold` |
| `older-row-no-age-check` | C30N | `way-a-row-loss-5` | `LossTold` |
| `out-over-hand` | (c) | `way-a-list-3` | `NoStrandedL` |
| `out-unanswered` | P1N | `way-a-held-1` | `VP1R` |
| `out-whatever` | J10 | `way-a-held-1` | `VP1R` |
| `own-before-signin` | Z9 | `way-a-way-back-1` | `WordCovers` |
| `own-list-ends-look` | J13 | `way-a-held-5` | `ResignedLookKept` |
| `own-log-copy-ignored` | MR2 | `way-a-moves-1` | `MovedNoRepeat` |
| `page-before-bid` | SV5 | `way-a-tiny-lost` | `ServiceGapFirst` |
| `pass-unreadable` | E1 | `way-a-refusal-5` | `AtLeastOnce` |
| `place-before-list-row` | MF12 | `way-a-moves-1` | `MovedNoUnaskedCopy` |
| `place-before-mark` | R2 | `way-a-paths-faults` | `AtLeastOnceP` |
| `plain-number` | RC1 | `way-a-recovery` | `RecListApplies` |
| `raw-header` | H1 | `way-a-takeover-found` | `NoRepeat` |
| `read-before-name` | S4 | `way-a-paths-faults` | `AtLeastOnceP` |
| `read-named-mail` | P2A | `way-a-held-2` | `VP2R` |
| `record-first` | MV5 | `way-a-moves-shown-1` | `VAllShown` |
| `refusal-clears-by-number` | C30D | `way-a-row-loss-4` | `RowTakenNamesOwnList` |
| `refusal-done` | 03 | `way-a-refusal-3` | `AtLeastOnce` |
| `refusal-drops-first-only` | MK6 | `way-a-behind` | `BehindNoRepeat` |
| `renew-without-compare` | C30R | `way-a-row-loss-6` | `LossTold` |
| `renewal-by-own-number` | RC4 | `way-a-recovery` | `RecOwedCopied` |
| `renewal-new-number` | Z15 | `way-a-renewals` | `noOlderTarget` |
| `renewal-no-first` | R2H | `way-a-lost-repeats` | `GapEntryFirst` |
| `renewal-time-as-copy` | RW2 | `way-a-row` | `RowNoFalseSign` |
| `repeat-own-number` | R2M | `way-a-lost-repeats` | `GapEntryFirst` |
| `replaced-left-alone` | J3 | `way-a-variant-1` | `VP3` |
| `resend-only` | N7 | `way-a-takeover-1` | `NumberCurrent` |
| `restore-keeps-memory` | 05 | `way-a-writes-5` | `NumberCurrent` |
| `row-lacks-note` | MF7 | `way-a-moves-1` | `NoEarlyFollowMail` |
| `row-lives-72` | RW1 | `way-a-row` | `RowNoFalseGap` |
| `row-lost-keeps-mark` | C30K | `way-a-row-loss-5` | `NoRepeat` |
| `row-no-condition` | SW2 | `way-a-writes-2` | `NumberCurrent` |
| `row-of-earlier-stay` | RS1 | `way-a-moves-shown-2` | `VAllShown` |
| `row-present-change` | RS3 | `way-a-moves-shown-2` | `VAllShown` |
| `rule-at-gap-only` | R2F | `way-a-lost-gaps` | `AtLeastOnce` |
| `running-owner-tells` | C30O | `way-a-row-loss-3` | `OnlyNewOwnerTellsRowLost` |
| `same-identity` | T2 | `way-a-takeover-4` | `AtLeastOnce` |
| `sent-again-new` | SV2 | `way-a-lost-records` | `AtLeastOnce` |
| `short-follow` | N2 | `way-a-takeover-4` | `NumberCurrent` |
| `slice-back-by-time` | T8D | `way-a-loss` | `AtLeastOnceL` |
| `slice-place` | MVT1 | `way-a-moves-shown-1` | `VAllShown` |
| `start-at-row` | MK2 | `way-a-behind` | `BehindNoLoss` |
| `start-from-record` | MF1 | `way-a-moves-3` | `MovedStandingCopied` |
| `start-without-time` | R1F | `way-a-quiet-log` | `GapNotForLoss` |
| `subagent-gap-number` | SF2 | `way-a-stays` | `BehindNoLossInStay` |
| `tail-no-mark` | N6 | `way-a-takeover-2` | `NoRepeat` |
| `takeover-by-newest-list` | MF11 | `way-a-moves-2` | `NoEarlyFollowMail` |
| `through-names-kept` | C1 | `way-a-paths` | `DirectMailPrivate` |
| `time-at-first-start` | R1H | `way-a-quiet-log` | `GapNotForLoss` |
| `unchecked-direct-name` | S1 | `way-a-paths` | `AtLeastOnceP` |
| `uncounted-leads-only` | Y2 | `way-a-way-back-3` | `WordCovers` |
| `unf-before-hand` | (a) | `way-a-list-1` | `NoStrandedL` |
| `unf-write-skipped` | (b) | `way-a-list-2` | `NoStrandedL` |
| `union-of-candidate-lists` | RC5 | `way-a-recovery` | `RecNoUnaskedCopy` |
| `unversioned-delete` | J8 | `way-a-held-4` | `ResignedLookKept` |
| `upstream-zero` | U1 | `way-a-refusal-4` | `WalkBackComplete` |
| `wait-if-leads` | Z6 | `way-a-way-back-3` | `NoTwoAgents` |
| `walk-stops-first` | (e) | `way-a-list-5` | `VP3L` |
| `woken-name-kept` | S3 | `way-a-paths-faults` | `DirectMailPrivate` |
| `word-any-identity` | MF8 | `way-a-moves-2` | `MovedStandingCopied` |
| `word-copies-at-signin` | Z17 | `way-a-held-found` | `VP1R` |
| `word-copies-at-signin` | Z17 | `way-a-list-found` | `VP1R` |
| `word-next-write` | MF4 | `way-a-moves-3` | `MovedStandingCopied` |
| `word-own-only` | Z16 | `way-a-held-found` | `VP1R` |
| `word-own-only` | Z16 | `way-a-list-found` | `VP1R` |
| `write-over-live` | J9 | `way-a-held-3` | `NoTakeLive` |
| `write-without-condition` | - | `way-a-list-found` | `NoTakeLive` |
| `writeback-order` | WB1 | `way-a-held-6` | `VP1R` |
| `written-back-as-new` | C30W | `way-a-row-loss-3` | `LossTold` |
| `zero-on-named` | N4 | `way-a-refusal-1` | `MailGoesOn` |
| `zero-row-no-gap` | C30Z | `way-a-row-loss-1` | `LossTold` |

These faults have no target:

| Fault | Label | What shows it instead |
| --- | --- | --- |
| `batch-condition-first-only` | N8 | Nothing shows it: it changes the condition of a batch, and the form writes each copy alone. |
| `batch-names-before` | N5 | Nothing shows it: it changes what a batch names, and the form writes each copy alone. |
| `done-anybody` | J1 | Not shown: nothing shows it. In the order of `doneAnybodyLookCaseTest` it ends the look for A too early, but C, which takes B over, copies B's closed record with A in it, so C reads A's mail, and `VP1`, `VP2` and `VP3` hold. In the start `pmD`, where the replaced session signs in again, the form itself breaks `VP2`. |
| `keys-without-owner-key` | T7 | Nothing shows it: it changes the condition of the write of the rows with the place, and the form writes each row on the condition of its own key. `row-no-condition` shows a late write of a row without that condition. |
| `leader-since-check` | V8 | `lossInsideRoundFindingTest` shows, on the form, the loss that it would repair: it is no fault but a stricter check, with which a round whose log changed its leader is read again. |
| `log-restore-passes-writes` | X1 | Not shown: nothing shows it, and a search of 20,000 samples found no violation. The wait of the tail follower covers a held write, and no start has both a stream without a quorum and a restore of the log. |
| `mark-ends-at-once` | MV4 | Nothing shows it, since it breaks no property: the old side begins at the mark, which the tool read before the end, so it delivers what the read-back no longer copies. |
| `never-ages` | WS2 | Nothing shows it, since it breaks no property: an old reading then counts until its connection ends, and every connection from before the closing ends inside the wait. |
| `own-place` | MV2 | Nothing shows it, since it breaks no property: the old side begins at or below the place that the tool read before the end, so it delivers whatever fan-out did not copy, and the host hides what it has shown. |
| `place-before-row` | SW1 | Nothing shows it, since it breaks no property: the place passes a message whose row is not stored, but the mailbox place waits for that row, so the next owner's read of the mailbox finds the copy and raises the number. |
| `place-no-owner` | SW3 | Nothing shows it, since it breaks no property: a former owner can only move the place back, and the next owner then handles messages again whose copies it finds. |
| `stale-list-ok` | W4 | Not shown: nothing shows it, and searches of 60,000 samples found no violation. A copy or a text goes out only up to its connection's end plus `CLOSING`, whatever the age of the list, and the wait covers that. |
| `writeback-keeps-number` | WB2 | Nothing shows it, since it breaks no property: the order of the entries stays, and each chain still ends at the same session. |

## Run it

```bash
bazel test //tests/models:formal_model_way_a_stays
```
