TestAVerifiedCloseWaitsForTheProductionCheckOfEachMerge: replaced, no new test. Commit 4d26a7c3db0f (#19888, retire implicit post-merge testers) renamed it to TestAVerifiedCloseStillRequiresEverySeparatelyPlannedDelivery and dropped its generated production tasks, so the renamed test no longer asks the check at each merge. The assertion, that a verified close waits for the post-merge check at each merge, is proved at close level by TestAnIssueClosesOnlyAfterItsNextChangeMergesAndItsChecksPassAtThatMerge and at result level by TestAnAfterMergeResultCountsOnlyAtACommitThatHoldsTheMerge; the renamed successor proves the reverse, since it closes a second delivery on one earlier after-merge pass.
TestARequiredProductionCheckHoldsVerifiedChildClose: replaced, no new test. Commit 4d26a7c3db0f (#19888, retire implicit post-merge testers) renamed it to TestAVerificationResultAtTheDeliveredMergeGovernsVerifiedChildClose in the same file: the old test held the child's verified close on a generated production task of the retired implicit tester, the renamed one holds it on the approved Verification's after_merge check d1 and names that check as the cause in both subtests. Its dropped subtest, "pending report keeps the tester live", tested the retired tester and no sentence of this check.
main: 3
5: target chosen: TestARefusedSettledCloseOfATreeWithNoArchitectLeftGoesToItsOwnArchitect has no census row and no test part of its own, so every shard label of the daemon binary runs it; the row names daemon_test_shard_44, the shard this check's other daemon rows use. It is named because its assertion prints the wrong recipient (controller); the mapped TestARefusedSettledCloseTellsTheArchitectOncePerCause fails under the same patch, but only by a count of zero.
16: 16.patch makes the early request_id lookup of a close (PrepareIssueClose) append a second issue.closed event when it finds the stored closed answer of the same request_id; the replay still answers that stored answer unchanged. It is shown in TestAVerifiedCloseByTheDaemonClosesAProtectedMergeWithPassingChecksOnce, not TestSignedDirectCheckTellsTheOriginalArchitectWhatStillLacksAPass: that test's daemon replay stage (replay-after-restart) drops a replayed input before the notice is queued, so it cannot show this fault.
13: evidence uses the first-pass stage: with the close request required, the architect receives nothing while all close requests are held, which is the same observation the check asks for.

## Audit against the words (FAULTS-01)

# v-done audit (DoneAudit)

Base: check-cases 77c6d4c33d74. That head is a rebase: 4946 files under packages/ differ from the earlier head b027cb23ffad, so the product code is not unchanged. Every patch (owner 1-16, new 16-26) applies to 77c6d4c33d74 and passes vetall.sh there. Every base and patch run in status.DoneAudit.tsv was made at 77c6d4c33d74, with the program's -test.run filter and test2json framing, and read with go_cases.

All 21 treatment rows pass at 77c6d4c33d74, run per target in one go-test run for each package: logs/v-done/treat-*.log.

## Coverage of text

| Sentence | Treatment | Control (fault: test, failing assertion) |
|---|---|---|
| [words: text, sentence 1] | TestSignedDirectCheckTellsTheOriginalArchitectWhatStillLacksAPass (first-pass stage) | 3: the same test, the first-pass mailbox is empty |
| [words: text, sentence 2] | same test, retained-production-ended stage | 11: that stage's mailbox is empty; 12: the notice goes to the reviewer, so the architect's mailbox is empty at first-pass; 13: the notice is queued only with a close request, so the mailbox is empty at first-pass |
| [words: text, sentence 3] | TestALateFailureOfMergedWorkStandsWithoutMovingSteps/tester,reviewer | 8: a tester step is started ("ended or started work"); 9: task c moves ("task c moved") |
| [words: text, sentence 4] | TestARefusedSettledCloseTellsTheArchitectOncePerCause, TestARefusedSettledCloseOfATreeWithNoArchitectLeftGoesToItsOwnArchitect, TestADispatchRefusedCloseTellsTheArchitectAndIsNotAskedAgain | 4: no notice; 5: the notice goes to the controller; 6: three notices for one cause |
| [words: text, sentence 5] | TestARefusedSettledCloseTellsTheArchitectOncePerCause | 7: a new cause sends nothing |
| [words: text, sentence 6] | TestAnAfterMergeCheckFailureOnTheOpenIssueTellsTheArchitectOnce | 18 (new): no message after the failure |
| [words: text, sentence 7] | TestALateFailureOfMergedWorkStandsWithoutMovingSteps; the issues test also checks the merged work stays delivered | 17 (new): the late failure reopens the merged task a ("task a moved") |
| [words: text, sentence 8] | TestAnIssueClosesOnlyAfterItsNextChangeMergesAndItsChecksPassAtThatMerge | 2: the open pull request is left out of the close basis |
| [words: text, sentence 9] | TestAnAfterMergeResultCountsOnlyAtACommitThatHoldsTheMerge; the issues test (after the second merge) | 19 (new): a pass at a branch build that lacks the merge stands at the merge |
| [words: text, sentence 10] | the issues test (closes at c3 only); TestAControllerTickRetriesASettledCloseWithoutAnIssueEvent | 1: the close is taken with the check pending; 19 shows the earlier build counting |
| [words: text, sentence 11] | the issues test (fail after close) | 23 (new): the fail after the close sets the issue back in progress |
| [words: text, sentence 12] | TestAFailAfterAVerifiedCloseReachesOnlyTheParentArchitectThatOwnsItsRemedy/a_closed_root_keeps_its_fail_and_tells_no_one; TestNativeReopenCarriesItsRequestIndependentlyOfTheLateFailure | 20 (new): an alert notice row; 21 (new): a controller notice row; 22 (new): the fail is not kept; 24 (new): the next authorized start does not carry the fail |
| [words: text, sentence 13] | TestAVerifiedCloseByTheDaemonClosesAProtectedMergeWithPassingChecksOnce | 10: a post-merge check is invented and holds the close; 26: a replayed close appends a second issue.closed |
| [words: text, sentence 14] | waits for the missing result: TestAControllerTickRetriesASettledCloseWithoutAnIssueEvent, TestAnAfterMergeCheckWithNoPassHoldsTheClose | 1 (close taken while the check has no pass). Continuing from review after the build is replaced: handed to v-in-flight, which the words name for that step |
| [words: text, sentence 15] | TestAVerifiedCloseWaitsForTheReportedCommitsInclusion | 25 (new): a confirmed inclusion does not count as delivery, the close is refused |
| [words: text, sentence 16] | TestAVerificationResultAtTheDeliveredMergeGovernsVerifiedChildClose (refusal names d1); TestARefusedSettledCloseOfATreeWithNoArchitectLeftGoesToItsOwnArchitect (the child's own architect gets the cause) | 1 (new row on the child test): both subtests answer closed; 5: the cause goes to the controller |
| [words: text, sentence 17] | direct-result trigger: TestSignedDirectCheckTellsTheOriginalArchitectWhatStillLacksAPass | 13, 14 for the direct-result trigger. Task-decision trigger: FIND, see below; no treatment and no control possible |
| [words: text, sentence 18] | same test (replay stages) | 15: a new trigger with the same list sends it again; 16 (new patch): a replay through a restart sends the list twice |

## Coverage of negative_control

| Sentence | Control |
|---|---|
| [words: negative_control, sentences 1-2] | 1 (close taken with a missing check: daemon tick test and child test), 2 (open next change left out of the basis; the issues test names the missing CLOSE_PULL_REQUEST_OPEN) |
| [words: negative_control, sentences 3-4] | 3: the first read names no missing check; the assertion names the check (merge-storage) it wanted |
| [words: negative_control, sentences 5-6] | 4 (suppressed: count 0), 5 (controller only: recipient), 6 (duplicated: count 3), 7 (second cause hidden: reason) |
| [words: negative_control, sentences 7-8] | 8 (tester inserted and started: the launch comparison), 9 (plan position changed: the plan comparison) |
| [words: negative_control, sentences 9-10] | 10: the no-check case (TestAVerifiedCloseByTheDaemon...) is refused with an invented after-merge check |
| [words: negative_control, sentences 11-12] | 11 (suppressed), 12 (sent to the reviewer's session); the test holds every close request and reads the architect's mailbox, so the omission shows with no refusal |
| [words: negative_control, sentences 13-14] | 13 (list only after a close request), 14 (direct-result trigger omitted); both fail at first-pass while close requests are held. Omitting the task-decision trigger: the product already omits it (FIND) |
| [words: negative_control, sentence 15] | duplicate on replay: 16. A notice after the first settlement: not possible, the product has no task-settlement trigger (FIND) |
| [words: negative_control, sentence 16] | not possible for the two task decisions (FIND). For direct results the test compares each ordered mailbox read with the expected list |

## FIND: no task-decision trigger of the outstanding list

Check v-done. Fault that stays green: omit the task-decision trigger ([words: negative_control, sentence 13]); the product has no such trigger, so [words: text, sentence 17] for a task decision, and the run steps that settle explicit tasks and require one receipt after the last settlement, cannot pass.
- packages/daemon/internal/workflow/engine.go:221-225 reads the outstanding checks for a DispatchResultChanged fact only when DirectVerification is set.
- packages/daemon/internal/intake/decode.go:835 sets DirectVerification only for a proven architect session's own result, so a result recorded by a task's agent never starts a read.
- packages/daemon/internal/daemon/workflow_lifecycle.go:126-129 drops every other result event the same way.
- packages/daemon/internal/daemon/notice_routing.go:90 tellOutstandingDeliveryChecks, which builds the list from close blockers, has no caller (added unused in commit 2ae02167cc13).
- A settled task decision only asks for the close (packages/daemon/internal/daemon/task_reconcile.go:4671 requestSettledTaskClose); with close requests held the architect receives nothing.

## Handed

[words: text, sentence 14], the part where the third issue continues from review after build A is replaced with B: the words say [words: run, sentence 32]; that check's map owns the build replacement and the retained review attempt.

## Rows changed, added and why

- Fault 1: Expect is now an alternation, so the same patch also names the new row on TestAVerificationResultAtTheDeliveredMergeGovernsVerifiedChildClose (subtests failure_keeps_the_child_open, repeated_close_preserves_the_verified_transition); each subtest fails at its own refusal assertion with the close answered closed. The diff is unchanged.
- Fault 16: 16.patch is replaced. The owner's patch (a replayed close request appends a second issue.closed) does not duplicate a notice to the architect; it moves to fault 26 unchanged on its row. The new 16.patch makes a replayed result event apply again and marks each read apart; on TestSignedDirectCheck... the replay across the restart before the first receipt gives the architect two copies of the same list at first-pass. The test's later replay stage (replay-after-restart) is not reached, because the test stops at the first duplicate. Both layers must fail for a replay to duplicate: with only the per-read mark (15.patch) the replayed event is dropped before the read.
- Faults 17-25: new, one row each, see the tables. 21 uses a classed controller notice kind: an unclassed kind is refused by the outbox and the test then fails at a write error, not at the copy.
- Faults 2-15: unchanged rows and patches; each verified at 77c6d4c33d74.
- Parent rows with subtests "-": faults 1 (TestAControllerTick...), 10 (TestAVerifiedCloseByTheDaemon...), 23, 2, 25, 24, 3-7, 11-16 name the parent test; each such parent fails with an assertion of its own that matches Expect, so no subtest column is needed.

## Notes on specific controls

- 19 does not show on the issues test: the issues test's stand-in answers the build comparison on another path, so it stays green there; the row names the checks test, whose assertion states the earlier build standing at the merge.
- 2: the close stays refused under the patch, by CLOSE_DELIVERY_MISSING of the next task; the assertion still shows the omitted CLOSE_PULL_REQUEST_OPEN.
- [words: text, sentence 17] and [words: negative control, sentence 13], [words: negative control, sentence 15] and [words: negative control, sentence 16] have runner-none rows and no treatment: no read of outstanding checks starts from a task agent's settled decision. packages/daemon/internal/daemon/notice_routing.go:90 (tellOutstandingDeliveryChecks) has no caller; packages/daemon/internal/daemon/task_reconcile.go:4671 (requestSettledTaskClose) is all a settled task decision starts; only the architect's own signed result starts the read (packages/daemon/internal/daemon/workflow_lifecycle.go:126-129). Reported to the lead as a product gap; a control becomes possible once the product has the trigger.
