# v-production, faults 1 to 14 (worker pr1)
Check file: checks/v-production.json, version 163, sha256 90ec0a7759e0962ea4924d2fc6dc0b4efbc15ec1b2efb11a80017c9a4b562972. All rows use this sha.
## Removed census tests and their successors
Commit 4d26a7c3db0f (fix(legion): retire implicit post-merge testers, #19888) removed the three census tests with runner none:
- TestTheProductionCheckOfATestedMergeGoesToItsTester: replaced by TestAttestedProtectedDeliveriesDoNotOfferAutomaticTesters. No fault of 1 to 14 needed it.
- TestGeneratedProductionFollowsEachProtectedMerge: replaced by TestSeparateProtectedDeliveriesKeepTheirOwnDependencies and the new TestSeparateDeliveryVerificationControls (a census test).
- TestGeneratedProductionChecksTheVerifiedProtectedDelivery: replaced by TestVerifiedCloseUsesTheProtectedDeliveryForAfterMergeChecks. Fault 8 uses it, with a treatment row.
## A patch that shows more than one fault
- 1.patch shows faults 1 and 3. The patch makes Dispatch add the generated production task after each protected merge again. That task is an unplanned tester (fault 1) and also a check step that Dispatch adds on behalf of the architect (fault 3). The same assertion in TestSeparateDeliveryVerificationControls proves both: the plan comparison finds the generated production slot (the protected merges exposed an automatic tester). Four cases fail. omitted_reviewer-only_delivery returns before that comparison.
## Treatment rows added (05:16Z rule)
- Fault 7: TestVerifiedCloseRequiresBuildCoverageForEachDelivery (closes package, closes_test_shard_1). It is not in this check's census, but it proves this check's sentence that, with separate builds or unproved containment, each uncovered delivery still blocks close. Case earlier_pass_misses_the_later_merge (after_merge and default_branch) uses the one pass at the earlier merge for the later delivery too. The earlier merge does not hold the later merge, and the close is refused with CLOSE_CHECK_PENDING for the later delivery. Worker pr2 adds control_case rows on the same test (faults 17 and 23) and no second treatment row.
- Fault 8: TestVerifiedCloseUsesTheProtectedDeliveryForAfterMergeChecks (workflow_test_shard_1), the successor of a removed census test. It proves this check's sentence that each result identifies a tested build containing the corresponding merge. Cases a_direct_delivery_checks_its_own_protected_merge and an_intermediate_merge_is_refused record a pass on a build that lacks the merge: the pre-merge head, or an intermediate merge that does not hold the terminal merge. The close is refused with CLOSE_CHECK_PENDING naming k1.
## Existing planted cases (control_case, no patch)
- Fault 6: TestSeparateDeliveryVerificationControls/missing_verification_pass_at_the_delivered_merge. The case leaves out the d1 pass, and the close is refused with CLOSE_CHECK_PENDING naming d1.
- Fault 8 (built in): the census row already maps fault 8 to the same case as fault 6. I wrote no duplicate row. The case runs and passes (8.clean.log). It plants a missing pass, which matches the words of fault 6 more than fault 8. So I also mapped fault 8 to the cases above that plant a build without the merge.
- Fault 9: TestSeparateDeliveryVerificationControls/unrelated_start_held_until_verification_passed. The case holds the unrelated start, and the check finds no attempt on the unrelated slot.
- Fault 10: TestSeparateDeliveryVerificationControls/suppressed_Dispatch_close. The case suppresses the close, and the close state is not closed and verified with exactly one issue.closed event.
- A duplicated close (fault 11) cannot use this test: every fault case of it returns before the close-once check. TestSettledTaskSnapshotRequestsItsVerifiedClose catches it instead.
## Readings chosen
- Faults 2 and 5: TestTheProductionCheckOfATestedMergeStartsUnderItsTestersClaim reads the worker claim (taskAgentKey) of legacy generated production attempts.
  - Fault 2 (reuse the previous tester without a task): a check that no task assigns to an agent runs under the claim of the earlier tester. The patch returns the agent of the latest attempt with the tester role.
  - Fault 5 (substitute the reporter): the check does not run under the agent that its task assigns, so another actor reports. The patch ignores the assigned agent.
- Fault 4 (omit the assigned start): the daemon does not start the assigned agent of a task that its team has already taken. The patch drops the launch of a launch-ready task that the team holds. TestNativeReconcileStartsUnrelatedWorkWhileProductionIsPending detects the missing start: the unrelated worker does not start while production is pending, and no process is spawned.
- Fault 11 (duplicate the final close): after Dispatch accepts the settled close, the daemon asks for the close a second time with a new request id. The close count in TestSettledTaskSnapshotRequestsItsVerifiedClose fails: it sees two requests at revision 13, not one.
## OPEN
- Faults 12, 13 and 14 need the check-task form, which main does not have. A plan task has no check field: PlanTaskInput and PlanTask in the Dispatch v2 schema have none, and report.PlanTask has none. So no task names its approved check and protected delivery.
  - Fault 12 (choose the first of two possible merges): no plan writer refuses a check task that has no direct merge or two direct merges. I found no ambiguous-delivery refusal in the Dispatch sources. No case can plant the choice, and no product change can express it.
  - Fault 13 (apply the omitted commit to the pull request head): a launch with no pull request already records its placement revision for a report that names no commit (TestedHead and CompletionHead in workflowstore/task_checks.go). Such a launch has no pull request head to use instead. I found no test on main where a launch with no pull request sends a report with no commit and then reads the commit it was judged at. TestTaskTesterReportIsJudgedAtTheCommitItNamesOrThePullHeadAtCompletion covers a tester that has a pull request, where using the pull head is the correct behavior.
  - Fault 14 (retarget a pending attempt to the other check): a plan edit on main has no check to change, so a pending attempt cannot be retargeted.
## No struck faults, no STAYS_GREEN
## Three groups
- (a) Struck or merged guesses: none struck. One merged: fault 3 uses 1.patch, because one assertion proves faults 1 and 3.
- (b) Faults the approved words require: 14 (faults 1 to 14; 8 comes from the census, not from the list).
- (c) Of (b), seen at the right assertion: 11. Six failed under a patch (1, 2, 3, 4, 5, 11). Five were refused by the test's own planted case, which passes on the clean tree (6, 7, 8, 9, 10). Three were not seen and are OPEN (12, 13, 14).
# v-production, faults 15 to 29 (worker pr2)
Check file: v-production.json, version 163, sha256 90ec0a7759e0962ea4924d2fc6dc0b4efbc15ec1b2efb11a80017c9a4b562972. The lead's note names v165; the file in the inbox is version 163.
Added faults: none. The twelve sentences of the negative control map onto faults 1 to 29 with no remainder.
- 15 OPEN: the assigned check task (a plan task with a `check` field), its waiting receipt and its settlement at the protected revision do not exist on main. The mapped test (TestSettledTaskSnapshotRequestsItsVerifiedClose) reads fixture snapshots only.
- 16 STAYS_GREEN: mutant tried in `checkkit.ClosePassAtDelivery` (judge each delivery by the check's newest result only). Stayed green: TestSeparateDeliveryVerificationControls, TestVerifiedCloseRequiresBuildCoverageForEachDelivery, TestAVerifiedCloseReadsAgainForAMergeItsReadDidNotCover, TestVerifiedCloseUsesTheProtectedDeliveryForAfterMergeChecks. No test on main records passes of one check at separate builds that each cover a different delivery.
- 17 EXISTING_CASE: TestVerifiedCloseRequiresBuildCoverageForEachDelivery, `different_repositories` in both phases (an uncovered delivery in a second repository blocks close). pr1 owns the one treatment row for this test. A product mutant in `issuekit.closeCheckVerdicts` (skip a merge that no result covers when the check has other results) was also seen failing this case at its close-refusal assertion ("the close answered 200 ... closed"). It is not delivered as a patch, because the planted case already proves the fault.
- 18 EXISTING_CASE: TestProtectedDeliveryWithoutVerificationCloses plants the retired `production_check_role: tester` setting and asserts no generated tester slot and a verified close. A treatment row was added.
- 19 EXISTING_CASE: TestTaskPlanRefusesTransitiveMergeWaitCycles plants plans whose merge check waits on a step that needs the merge's delivery, and asserts a PLAN_INPUT refusal that names the merge cycle. A treatment row was added.
- 20 SHOWN: patch 20 (CurrentInputs no longer holds a task that needs a separately merging task until that task's delivery) fails all five subtests of the census test in requireFollowHeld.
- 21, 22, 24, 25, 26, 28, 29 OPEN: they need a named check on a task, an assigned check task with its role default, or a runner that publishes a joint pass from per-subject cases. None is on main.
- 23 EXISTING_CASE: TestVerifiedCloseRequiresBuildCoverageForEachDelivery, `first_check_alone_on_the_joint_build` and `second_check_alone_on_the_joint_build` (one of two separate checks passes on the joint build; the other stays pending for both deliveries).
- Shared patch: fault 27 (start a second tester) uses pr1's patch 5 (`tests/census/infra-3570/faults/v-production/5.patch`). It fails TestTheProductionCheckOfATestedMergeStartsUnderItsTestersClaim at line 60, the same line as fault 5. My own narrower patch (only a tester task with no attested input gets a fresh key) fails the same line. It is kept out of the delivery so that one assertion has one product change.
Readings taken:
- 19: "Make the merge wait on the step that depends on it" read as the plan shape a test already plants (a merge check waiting through a delivery consumer), detected as a refused plan.
- 20: the census test's `follow` task (it needs the merging task `first`) stands for the assigned check that needs the merge.
- 21: "its report" read as the report of the step that depends on the merge. On main that step has no check set.
- 23: "use one separate check for both deliveries" read as one of two separate checks passing while the other is still required for both deliveries.
- 27: "start a second tester" read as the post-merge check running under a worker other than the tester that attested the merge.
(a) Guesses struck or merged: 0 struck; 1 merged (27 shares pr1's patch 5 with fault 5).
(b) Faults the approved words really require in 15 to 29: 15, of which 8 have no product code on main (15, 21, 22, 24, 25, 26, 28, 29, all OPEN).
(c) SEEN failing at the right assertion: 2 by patch (20, 27); 4 by existing planted cases that pass on the clean tree (17, 18, 19, 23); 1 STAYS_GREEN (16).
