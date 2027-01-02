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
