# v-attest and v-attest-combined: faults 1 to 8
The two checks have the same text, run and negative control. The check files I read are at version 163. The instruction names version 165.
Groups:
- (a) Guesses struck or merged into another fault: none. Faults 4.1 and 4.2 stay separate because each fails at its own assertion.
- (b) Faults that the approved words require: 1, 2, 3, 4.1, 4.2, 5, 6, 7, 8 (9 faults).
- (c) Faults of (b) seen failing at the right assertion: 1, 3, 4.1, 4.2, 5, 6, 7, 8 (8 faults). Fault 2 is OPEN.
## Readings taken
- Fault 1 (return A before R reports): Dispatch refuses the return in RetryTask until every confirmed check of the failure round has reported. The mutant removes only that wait.
- Fault 3 (rerun only the failed checker): a passed checker's pass keeps standing after the work it checked changes, so it does not run again on the new work. The mutant is in attemptPassStands.
- Fault 4.1 (omit the preceding report): the launch confirmation that Dispatch sends for the repeat review brief omits the preceding review report. The daemon writes the brief only from that report, so the brief omits it too.
- Fault 4.2 (omit the reviewed revision): the review comparison omits the revision that the preceding review checked. That revision starts the review range ("range evidence").
- Fault 5 (drop B's verdict), the main fault: a report that fails A and passes B records a failure of every attested target, so B loses its pass.
- Fault 8 (record a defect instead of returning undelivered work): the defect path also takes work that was not delivered, so no failure round opens and the report decision turns to pass.
- Fault 6 (use original untested inputs for C): a task that needs a returned and rechecked input binds that input's original attempt, not the current checked one. The mutant is in CurrentInputs. Dispatch then refuses the rerun review's launch at the new head ("the run or launch is not current"), so the task cannot start on the checked work. The mapped test (independent passes at merge) does not read C's inputs, so I used the rerun case of TestAnOrdinaryNewHeadSendsTheDeliveryBackAndItsChecksRunAgain. It is in both censuses.
- Fault 7 (keep A's old pass because A is done): I read "done" as a task that Dispatch has closed. Dispatch calls that state stopped. A closed task's pass keeps standing after a check names it failed. The mutant is in attemptPassStands: a named failure no longer takes away the pass of a closed task. The test that catches it, TestTaskFailedReviewWhileProducerIsClosedSurvivesRelease/failure_after_the_producer_stops, is in neither census, so both files have a treatment row for it.
## One patch for each fault, and rows in both files
Each fault has one patch under this directory. Both files use that patch.
- The v-attest census does not contain TestTaskTesterReportReturnsOnlyItsNamedInputAfterFailure (fault 5). rows/v-attest.tsv has a treatment row for it.
- The v-attest-combined census does not contain TestTaskFailureRoundCapturesOnlyConfirmedChecks (fault 1). It does not contain TestAssignedReviewComparisonIsBoundToItsOriginalLaunch/exact_prior (faults 4.1 and 4.2) either. rows/v-attest-combined.tsv has a treatment row for each. Each of these tests passes on the clean tree.
- The combined census has a daemon brief test, TestTaskLaunchDeliversTheImmediatelyPrecedingReview. It builds its launch confirmation in the test, so a Dispatch patch cannot reach it. A daemon patch would be a second product change for the same fault, so I did not write one.
- Fault 8 fails a different census test in each file: TestTaskFailureRoundCapturesOnlyConfirmedChecks in v-attest and TestTaskTesterReportReturnsOnlyItsNamedInputAfterFailure in v-attest-combined. Its Expect line is an alternation that matches both failures. The combined logs are 8.combined.mutant.log and 8.combined.clean.log.
- Targets: every row uses //packages/envoy/internal/dispatch/api/tests/workflow:workflow_test_shard_1. That BUILD.bazel has one go_test with six shards, and both censuses use shard_1 for every test of this package.
## Open fault
- Fault 2 (give returned work an unrelated fresh agent): the daemon picks the agent of a returned attempt from the plan's agent key. No census test checks that the return reaches the implementation task's own session or agent key. No other Dispatch or daemon test that I can run checks it either.
  - TestComposedWorkflowReturnLifecycleLive checks it. It has the e2e build tag, and BUILD.bazel declares no target for it, so CI does not run it.
  - TestOwnerStepsClientLive checks it in its planned part. Its target is a proof test under scripts/e2e. That script runs bazel test when it runs outside Bazel, so I could not run it here. It may catch a daemon mutant in CI. I did not test this.
  - If that proof test cannot be used, fault 2 stays green.
