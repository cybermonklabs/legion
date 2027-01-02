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
  - The patch for fault 2 is faults/v-attest/2.patch (taskAgentKey gives a returned attempt a fresh agent key). It applies, and the daemon package builds. The test label is //scripts:owner_steps_client_planned_test. On the build cluster the --sh mode, which can apply a patch, has no bazel or bazelisk, so the mutant could not run (logs/v-attest/2.mutant.log). The --bazel mode cannot apply a patch. No row uses 2.patch.
- Fault 2 SHOWN on the build cluster: //scripts:owner_steps_client_planned_test (TestOwnerStepsClientLive, planned part) passes at 231843db and fails at owner_steps_client_live_test.go:303 ("a did not return to its own session with the finding") at a commit that is 231843db plus 2.patch. The target is a daemon_proof_test that runs scripts/e2e/owner-steps-client.sh; it takes no -test.run filter of its own.
# v-attest and v-attest-combined, faults 9 to 18 (worker at2)
The approved words of the negative control split, after the eight faults of the other worker, into
ten clauses. Each of the ten has its own patch, its own failing assertion and a green clean run.
The two checks are twins: one patch each, and a row in each check's own rows file.
## Readings I had to choose
- Fault 11, "accept its old output as current": the mapped test for the notice faults has no
  dependent that reports, so its scenario cannot show a dependent keeping an old output. I read the
  clause as a dependent whose pass stays standing after an input it needs goes stale, and showed it
  on the ordinary-new-head test, case1, where the acceptance task needs its input but attests
  nothing. The mutant is limited to inputs that are needed and not attested, so it does not overlap
  the checker faults of faults 1 to 8.
- Fault 13, "require a final reviewer to have its next pass before starting": the guess list gives
  no mapped test. I read it as the reviewer's own waiting pass, which can never settle once its
  input changed, still holding its slot, so the reviewer cannot start again. It fails at the rerun
  assertion of the repeat-review test. Fault 12 is the standing assertion of that same test, at a
  different line and from a different product change.
- Fault 14, twin rows: the combined check's census has no row for the daemon test that catches this
  fault. I added a treatment row beside the control row, with the target the combined census uses
  for its own daemon test of the same package (shard 13). The base check uses the target its own
  census gives (shard 12).
- Fault 16, "remove the approved check on cancellation": the approved check is the Verification
  check whose recorded result at the head is a failure. The mutant drops every failure that is not
  task evidence once any slot is cancelled.
- Fault 17, "refuse the authorized cancellation before it commits": the one authorized cancellation
  in the mapped test is the plan write of the daemon. The mutant refuses every cancellation at the
  plan input, so the write that the test expects to succeed is refused.
  The first patch refused them in a `default:` case of the switch. Under Bazel, nogo's unreachable
  analyzer then refused the build (the line after the switch could not be reached), and a go test run
  does not run that analyzer. The patch now refuses them in an `if` after the switch, with the same
  refusal. At 62510ddc it builds under Bazel and fails no_other_independent_pass at
  workflow_task_cancelled_checker_test.go:90 (branch infra-3570/attest-f17 a0fcae40).
- Faults 15 and 18 both concern what the merge gate reads after a cancellation. The words name them
  separately, and each has its own subtest and its own assertion, so they stay separate.
## Patches that show several faults
None. Each of the ten faults has one product change and one failing assertion of its own.
## Faults that stay green
None. Every fault in this scope fails a named test case by its own assertion.
## Added faults
None. The approved words name ten clauses after fault 8, which are faults 9 to 18. There is no
fault the lists miss, so no number after 18 was added.
## The three groups
- Guesses struck or merged into another fault: none; each of faults 9 to 18 is one clause of the
  approved words.
- Faults the approved words require: ten, faults 9 to 18.
- Of those, seen failing at the right assertion: ten.
The words I worked from are the negative control of the check file in the faults checks directory;
its version field reads 163.

## Joined scenario patches (the .2 patches)
The joined daemon scenario TestAnAttestedRoundReturnsOnlyTheNamedInputAndChecksTheCorrectedJoinAgain
(target //packages/daemon/internal/daemon:daemon_attest_round_test) carries case 1 on one issue. Each
.2 patch holds the product change of its fault and an Expect line that matches that test's own
failure message. Each was run once against a locally built Dispatch with the fault and failed at
its named assertion; the same test passes without any fault.
- 1.2: the driver's return of A is answered before R reports (want 409).
- 3.2: after the corrected join only T is given a brief; R's passed check does not run again.
- 4.1.2: the repeated review brief lacks the preceding review report line.
- 4.2.2: the review range bound to the repeated review's launch has no previous revision.
- 5.2: T's round records every attested target as failed, not A alone.
- 6.2: a new patch. A task that builds on checks binds the first, untested reports of those checks,
  so C's checkout of the checked input holds A's broken file and no edit by T.
- 8.2: T's failure of undelivered A is recorded as a defect and T's decision turns to pass.
- 9.2: D's session gets no notice when A fails.
- 10.2: D's running attempt is repointed to A's new attempt.
- 2.2: a daemon-side change. The return of A runs as a fresh agent in a new session, not in A's own.
- 11.2: a dependent with one unchecked input keeps its old output as current after that input
  returns. Dispatch marks such a report stale when it arrives, so the patch skips that decision in
  both places that make it and keeps the pass standing; D's old report then stands. The original
  fault 11 patch changes only the standing of every task with unchecked inputs, so it fails
  earlier, at J's rerun.

## Scratch Dispatch scenarios for cases 4 to 7
Three tests in packages/envoy/internal/dispatch/api/tests/workflow/workflow_task_attest_scenarios_test.go
carry cases 4 to 7 on scratch Dispatch; the test driver plays the daemon and the agents. Under
Bazel with the race detector, each ran green six times (one run for each shard target, all three
tests selected by name): the repaired and done inputs in 7.0 to 10.2 s, candidate S in 11.7 to
13.4 s, the cancelled checker in 5.7 to 9.1 s. Each patch below was applied alone on a remote run
with plain go; the baseline of that run was green, the named test failed at the Expect line, and
the two other tests passed.
- 7.2 (cases 4 and 5): done A keeps its pass after T names it failed, so it does not return.
- 12.2 (case 6): the pass of a repeat review that pushed counts at the requested head.
- 13.2 (case 6): the final reviewer's waiting pass holds its slot, so it cannot start again.
- 15.2 (case 7): the cancelled checker counts as an independent pass in the copy with no other pass.
- 16.2 (case 7): the cancellation drops the approved check that has not passed.
- 17.2 (case 7): the plan write refuses the cancellation, in every copy.
- 18.2 (case 7): the cancelled slot still counts as a missing task check. It fails every copy;
  its Expect line names the copy with another independent pass and every approved result.


## The release read after a cancellation
The cancellation scenario reads the cancelled checker's launch by its stable task key
(default/named), not by its plan id. The cancelling plan drops the checker from its tasks, so a
read by plan id finds no slot and Dispatch answers 404 RUN_REPORT_NOT_FOUND
(packages/envoy/internal/dispatch/api/issues/workflow_tasks.go:86-90, MatchTask in
packages/envoy/internal/dispatch/workflowstore/task_snapshot.go:336-347). A read by the stable key
finds the cancelled slot and Dispatch answers 409 RUN_REPORT_CONFLICT, the launch is not current
(workflow_tasks.go:101-104). The launch row itself stays. The stable-key read shape is the one of
packages/envoy/internal/dispatch/api/tests/asks/plan_work_disposition_test.go:219-220; the 409 of a
stopped launch is the one of packages/envoy/internal/dispatch/api/tests/workflow/workflow_task_closed_round_test.go:81-82.
No other test on the base branch reads a cancelled task's launch.

## The independence scenario for cases 2 and 3
TestTwoChecksThatFailOneInputReturnItOnceAndItsAuthorDoesNotReviewWorkThatHoldsIt (target
//packages/daemon/internal/daemon:daemon_attest_findings_test) needs the daemon repair whose check
conflict search goes through the checks that the reviewed work needs. That repair is open as its
own pull request; this branch carries its two commits, picked with their origin. Without them the
test fails because the daemon gives the final review of C to the agent that wrote A. With them the
test passes.
- 14.2 (case 3): takes that repair back, so the final review of C goes to A's author again.
