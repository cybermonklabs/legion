1 existing_case: TestTaskDeliveryNeedsTheExactForwardedHeadAndProtectedBase/carried_head_on_intermediate_base lands the carried head on an intermediate base and requires no delivery and no start; it runs and passes.
2 existing_case: TestTaskDeliveryNeedsTheExactForwardedHeadAndProtectedBase/different_head_on_protected_base lands a head other than the one the gate confirmed (the confirmation is obsolete for it) and requires no delivery and no premature start of the dependent; it runs and passes.
3 subtests_dash: the rows of 3, 4, 7 and 8 name subtests as - because both subtest names of TestPlanTwinsStartOnTheReportedRevisionOrOnTheProtectedDelivery hold a comma; each of these patches fails both subtests.
10 mutant: merger and retro are generated for every plan task; TestGeneratedRolesKeepTwoMergingTasksIndependent fails where the review task that no merging task names gets a ready merger.
13 mutant: the generated merger waits for the retro's report; TestGeneratedMergerAndRetroUseOrdinaryTaskCustody fails where the standing review readies the retro alone.
18 shared: one patch (18.patch, the gate reads the forward-merge manual-results setting as off) shows 18 on TestAMergeOfMainLeavesAManualCheckOpenUntilTheMergerRecordsItsCarry (the merger's carry withheld) and 18.1 to 18.4 on TestEachMergeOfMainKeepsThePlannedPassesAndWaitsForEachManualDecision; each row fails at the same withheld-decision assertion.
18.1 split: the withheld carry of the manual check at the clean merge of main.
18.2 split: the withheld carry of the manual check at the conflict resolved with the reported behaviour intact.
18.3 split: the withheld new run with its control at the conflict resolution that changes behaviour and a check input.
18.4 split: the withheld new run with its control at the clean merge with an extra edit in the merge commit.
19 existing_case: TestTaskMergeGateRefusesAJoinThatChanged/ordinary_commit_after_approval plants an ordinary commit after approval and requires the earlier pass and acceptance not to count; it runs and passes.
20 mutant: the daemon holds the merge of a line without an acceptance step; the rows name subtests as - because the failing subtest name holds a comma.
21 existing_case: TestTheMergeBotDoesNotCarryAcceptanceAcrossAnOwnCommit plants an own commit after acceptance and requires the acceptance not to count; it runs and passes.
22 existing_case: TestTaskMergeGateRefusesAJoinThatChanged/forward_merge_with_replaced_runner_input plants a changed input of the join and requires the old receipts stale and the gate failing; it runs and passes.
23 mutant: the existing control_case row for 23 named a case that withholds a post-merge result of the two-merge graph, which is fault 28; that row now names 28, and a mutant shows 23 (the merger ready before the attester's pass).
25 mutant: the cancellation marks the obsolete pull request closed; shown on its mapped test, where the pull request changes before its owner acts.
27 mutant: shown on TestIndependentParentWorkDeliversWhileItsChildIsOpen, the test of the graph in which the unrelated parent work merges while the child is open.
28 existing_case: TestSeparateDeliveryVerificationControls/missing_verification_pass_at_the_delivered_merge withholds one required post-merge result after both protected writes and requires the close refused; it runs and passes.
9 open: mapped test missing (TestOnlyANamedMergeTaskSelectsASeparateDelivery); no mutant against another test of the map was tried yet.
11 open: mapped test missing (TestNamedMergeCompletesUnchangedWorkWithoutAPull); no mutant against another test of the map was tried yet.
12.1 split: the unchanged producer result blocked on a protected write. open: mapped test missing (TestEachConsumerOfUnchangedWorkStartsOnItsNamedResult); no mutant against another test of the map was tried yet.
12.2 split: the result of its named merge task blocked on a protected write. open: mapped test missing (TestEachConsumerOfUnchangedWorkStartsOnItsNamedResult); no mutant against another test of the map was tried yet.
16 open: no mutant run yet against TestEachMergeOfMainKeepsThePlannedPassesAndWaitsForEachManualDecision.
17 open: no mutant run yet against TestEachMergeOfMainKeepsThePlannedPassesAndWaitsForEachManualDecision.
