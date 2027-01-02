# Decisions for the `none` rows of before_merge checks
Map: branch infra-3570/check-cases, commit 231843dbc895, main 9a4843b011c5.
Rows: 106. GAP 45, COVERED 36, REPLACED 13, WRONG_ROW 9, OPEN_PR 3.
`sentence_ref` locates the check sentence each row serves: field (text, run or negative_control), character offset, length and the sha256 of the sentence in lower case with single spaces. Read it in the check's results record; this public file holds no check text.
OPEN_PR: 289 of 776 open pull requests scanned for an added func (diff against the merge base).

| check | row test / subtests / role | decision | replacement / covered by / pull request | sentence ref |
|---|---|---|---|---|
| v-actual-dependency (no result) | TestPlanDependencyReleasesWhenTheMergesLandInTheOtherOrder / - / treatment | COVERED | TestPlanDependencyWaitsForEachProtectedMerge, TestABlockerIsMetByItsPlannedProtectedIntegrationsWhileItsIssueIsOpen | text @138 |
| v-agent-failures (no result) | TestAnArchitectsIssueIsToldEachTimeItsFailedLaunchesReachTheLimit / - / treatment | COVERED | TestAChildArchitectsRepeatedFailureReachesItsCurrentParentAlone, TestEachIssuesObligationOutlivesItsDeadArchitectAndReachesItsCurrentArchitectAlone, TestLaunchFailuresExhaustAWorkerWhileArchitectsContinueUntilStopped | text @122 |
| v-agent-failures-combined (no result) | TestAnArchitectsIssueIsToldEachTimeItsFailedLaunchesReachTheLimit / - / treatment | COVERED | TestAChildArchitectsRepeatedFailureReachesItsCurrentParentAlone, TestEachIssuesObligationOutlivesItsDeadArchitectAndReachesItsCurrentArchitectAlone, TestLaunchFailuresExhaustAWorkerWhileArchitectsContinueUntilStopped, TestChargedLaunchFailuresAreSpacedByTheBackoff | text @122 |
| v-child-wait-defaults (no result) | TestComposedWorkflowsLive / - / treatment | COVERED | TestComposedWorkflowsLive | run @0 |
| v-child-wait-defaults-combined (no result) | TestComposedWorkflowsLive / - / treatment | COVERED | TestComposedWorkflowsLive | run @0 |
| v-engine-close-basis-combined (no result) | TestAVerifiedCloseWaitsForTheProductionCheckOfEachMerge / - / treatment | COVERED | TestAVerifiedCloseWaitsForTheReportedCommitsInclusion, TestAVerifiedCloseRefusesARecordedDefect, TestAVerifiedCloseRefusesAnOpenAsk | text @131 |
| v-engine-controller-feeds (no result) | TestTheControllerGetsNoAutomaticNoticeOfTheseSixEvents / - / treatment | COVERED | TestNoFactOfTheDaemonsOwnWorkQueuesAControllerNotice, TestTheControllerTickQueuesNoTickNotice, TestThePeriodicTurnQueuesNoControllerNoticeWhenTheDispatchReadFails, TestTheControllerTickWakesNoControllerWhateverTheSlots, TestARunOfProviderErrorsSendsTheControllerNoNotice | text @134 |
| v-engine-controller-feeds (no result) | TestAQueuedControllerNoticeOfAKindNoLongerSentIsSettledUnsent / - / treatment | COVERED | TestNoFactOfTheDaemonsOwnWorkQueuesAControllerNotice, TestTheControllerTickQueuesNoTickNotice, TestThePeriodicTurnQueuesNoControllerNoticeWhenTheDispatchReadFails, TestARunOfProviderErrorsSendsTheControllerNoNotice, TestTheControllerTickWakesNoControllerWhateverTheSlots | text @134 |
| v-engine-controller-feeds-combined (no result) | TestTheControllerGetsNoAutomaticNoticeOfTheseSixEvents / - / treatment | COVERED | TestNoFactOfTheDaemonsOwnWorkQueuesAControllerNotice, TestARunOfProviderErrorsSendsTheControllerNoNotice, TestTheControllerTickQueuesNoTickNotice, TestThePeriodicTurnQueuesNoControllerNoticeWhenTheDispatchReadFails, TestTheControllerTickWakesNoControllerWhateverTheSlots | text @134 |
| v-engine-exhausted-outage (no result) | TestAnArchitectsIssueIsToldEachTimeItsFailedLaunchesReachTheLimit / - / treatment | COVERED | TestAChildArchitectsRepeatedFailureReachesItsCurrentParentAlone, TestAMovedChildArchitectsFailureReachesOnlyItsCurrentParentOnceItFailsAgain | text @55 |
| v-engine-exhausted-outage-combined (no result) | TestAnArchitectsIssueIsToldEachTimeItsFailedLaunchesReachTheLimit / - / treatment | COVERED | TestAChildArchitectsRepeatedFailureReachesItsCurrentParentAlone, TestAMovedChildArchitectsFailureReachesOnlyItsCurrentParentOnceItFailsAgain, TestEachIssuesObligationOutlivesItsDeadArchitectAndReachesItsCurrentArchitectAlone | text @55 |
| v-engine-issue-machine (no result) | TestAPersonsApprovalOfAStoppedRootIsKeptForTheArchitectOfItsPersonsTodo / - / treatment | COVERED | TestAPersonsAnswerOnAParkedTreeIsKeptForItsArchitect, TestARootReadmittedAfterAKeptDecisionStartsItsArchitectNamingIt, TestAnAnswerOrTheControllersTodoLeavesAStoppedRootUntilItsPersonsTodo | text @476 |
| v-engine-issue-machine (no result) | TestFreshSpecApprovalLeavesTheRootParkedUntilThePersonsTodo / - / treatment | COVERED | TestAStoppedRootNeedsAnAuthorizedTodoEvenAfterSpecApproval, TestAnAnswerOrTheControllersTodoLeavesAStoppedRootUntilItsPersonsTodo | text @408 |
| v-engine-issue-machine (no result) | TestPersistedHandoverRespectsThePersonsLaterParkInDispatch / - / treatment | COVERED | TestR35StoppedChildCannotResumeByReparenting, TestAnUnlistedCancelledChildNeedsAnAuthorizedTodo, TestAStoppedRootNeedsAnAuthorizedTodoEvenAfterSpecApproval, TestAnAnswerOrTheControllersTodoLeavesAStoppedRootUntilItsPersonsTodo | text @367 |
| v-engine-replay-combined (no result) | TestALostBacklogMoveStopsTheIssueWhenTheIntakeGivesUpItsEvent / - / treatment | COVERED | TestBacklogStopTheGapsRosterReadTakesALostBacklog, TestABacklogMoveCutsTheTurnOfEachWorkerItStops | text @85 |
| v-engine-run-epoch-combined (no result) | TestEachCheckOfMayIStartRefusesOnItsOwn / - / treatment | COVERED | TestATaskPromptTheDaemonRefusesReachesNoAgent, TestAStopAfterALaunchIsBoundRefusesThatLaunchAfterTheIssueResumes, TestTaskDeliveryNeedsDurableProcessAndSessionCustody | text @171 |
| v-engine-session-machine (no result) | TestAnArchitectsIssueIsToldEachTimeItsFailedLaunchesReachTheLimit / - / treatment | COVERED | TestEachCrossingOfAnArchitectsFailedLaunchesQueuesItsOwnNotice, TestLaunchFailuresExhaustAWorkerWhileArchitectsContinueUntilStopped, TestAChildArchitectsRepeatedFailureReachesItsCurrentParentAlone | run @719 |
| v-engine-session-machine-combined (no result) | TestAnArchitectsIssueIsToldEachTimeItsFailedLaunchesReachTheLimit / - / treatment | COVERED | TestEachCrossingOfAnArchitectsFailedLaunchesQueuesItsOwnNotice, TestLaunchFailuresExhaustAWorkerWhileArchitectsContinueUntilStopped | text @525 |
| v-engine-session-machine-combined (no result) | TestARunOutWorkerTellsItsArchitectOnceAndAFailingRootArchitectTellsTheControllerNothing / - / treatment | COVERED | TestLaunchFailuresRunOutIntoExhausted, TestFailedTaskLaunchNotifiesItsArchitect, TestLaunchFailuresExhaustAWorkerWhileArchitectsContinueUntilStopped | text @455 |
| v-merge (no result) | TestSeparateMergeReleasesOnlyItsDependent / - / treatment | COVERED | TestAMergeTaskHoldsOnlyTheImplementerThatNamesIt | text @0 |
| v-merge-ordinary (no result) | TestSeparateMergeReleasesOnlyItsDependent / - / treatment | COVERED | TestAMergeTaskHoldsOnlyTheImplementerThatNamesIt, TestPlanTwinsStartOnTheReportedRevisionOrOnTheProtectedDelivery | text @0 |
| v-merge-ordinary (no result) | TestAuthoredMergeTaskSwapsConsumerReadinessWithNeeds / - / treatment | COVERED | TestAMergeTaskHoldsOnlyTheImplementerThatNamesIt, TestPlanTwinsStartOnTheReportedRevisionOrOnTheProtectedDelivery | text @54 |
| v-merge-ordinary (no result) | TestAJoinWithAChangedInputNeedsANewReviewAndKeepsItsRetro / - / treatment | COVERED | TestTaskMergeGateRefusesAJoinThatChanged, TestARetryAfterAReturnedMergeStartsOnlyTheMerger | text @2421 |
| v-nested-combined (no result) | TestComposedWorkflowsLive / - / treatment | COVERED | TestChildRunWithoutMergeReleasesParentOnVerifiedClose, TestPlanDependencyRequiresCurrentVerifiedClose, TestAChildJoinMergesOnlyAfterTheChildArchitectAcceptsIt, TestACancelledChildCloseCompletesNoParentTask | text @240 |
| v-production (no result) | TestTheProductionCheckOfATestedMergeGoesToItsTester / - / treatment | COVERED | TestTheProductionCheckOfATestedMergeStartsUnderItsTestersClaim | text @230 |
| v-review-pass (no result) | TestComposedWorkflowsLive / - / treatment | COVERED | TestComposedWorkflowsLive, TestComposedWorkflowsLive, TestComposedWorkflowsLive, TestComposedWorkflowsLive | run @0 |
| v-branch-ci-evidence (no result) | TestLeakCheckPrePushRefusalShowsMatch / - / treatment | GAP |  | text @129 |
| v-cancel-last-task (no result) | TestLastTaskCancellationOnAnUpgradedPlan / - / treatment | GAP |  | run @414 |
| v-child-fixtures (no result) | TestALostBacklogMoveStopsTheIssueWhenTheIntakeGivesUpItsEvent / - / treatment | GAP |  | text @206 |
| v-defect-beside-run (no result) | TestDefectsBesideARunHoldTheNextChangeUntilTheWaitingWorkIsDelivered / - / control_case fault 1 | GAP |  | negative_control @28 |
| v-defect-beside-run (no result) | TestDefectsBesideARunHoldTheNextChangeUntilTheWaitingWorkIsDelivered / - / control_case fault 4 | GAP |  | negative_control @239 |
| v-engine-controller-feeds (no result) | TestControllerPromptHasNoDispatchRecords / - / treatment | GAP |  | text @321 |
| v-engine-controller-feeds (no result) | TestARunOutWorkerTellsItsArchitectOnceAndAFailingRootArchitectTellsTheControllerNothing / - / treatment | GAP |  | text @466 |
| v-engine-controller-feeds-combined (no result) | TestControllerPromptHasNoDispatchRecords / - / treatment | GAP |  | text @321 |
| v-engine-controller-feeds-combined (no result) | TestARunOutWorkerTellsItsArchitectOnceAndAFailingRootArchitectTellsTheControllerNothing / - / treatment | GAP |  | text @134 |
| v-engine-session-machine (no result) | TestARunOutWorkerTellsItsArchitectOnceAndAFailingRootArchitectTellsTheControllerNothing / - / treatment | GAP |  | text @455 |
| v-engine-tree-removal-combined (no result) | TestTheDaemonSchemaHoldsNoTreeState / - / treatment | GAP |  | text @112 |
| v-engine-typed-events (no result) | TestARunOutWorkerTellsItsArchitectOnceAndAFailingRootArchitectTellsTheControllerNothing / - / treatment | GAP |  | text @364 |
| v-experiment-combined (no result) | TestEachFixedGroupDeliversItsAcceptedRevisionOnce / - / control_case fault 5 | GAP |  | negative_control fault 5 @-1 |
| v-issue-create-scope (no result) | TestProjectScopedIssueCreateTokenIsBoundStrictlyToItsOneProject / - / control_case fault 4 | GAP |  | negative_control @251 |
| v-issue-create-scope-combined (no result) | TestProjectScopedIssueCreateTokenIsBoundStrictlyToItsOneProject / - / control_case fault 4 | GAP |  | negative_control @251 |
| v-merge (no result) | TestSeparateMergeOnlyAttesterCanStartBeforeDelivery / - / treatment | GAP |  | text @264 |
| v-merge-group-check-combined (no result) | TestMergeGroupCIAndDispatchResultsAreIndependent / - / control_case fault 1 | GAP |  | negative_control @0 |
| v-merge-group-check-combined (no result) | TestMergeGroupCIAndDispatchResultsAreIndependent / - / control_case fault 2 | GAP |  | negative_control @96 |
| v-merge-ordinary (no result) | TestSeparateMergeOnlyAttesterCanStartBeforeDelivery / - / treatment | GAP |  | text @2280 |
| v-merge-ordinary (no result) | TestGeneratedProductionFollowsEachProtectedMerge / - / treatment | GAP |  | text @915 |
| v-merge-ordinary (no result) | TestAJoinOfDeliveredAndReportedWorkHasItsOwnPullRequest / - / treatment | GAP |  | text @365 |
| v-merge-ordinary (no result) | TestOnlyANamedMergeTaskSelectsASeparateDelivery / - / treatment | GAP |  | text @699 |
| v-merge-ordinary (no result) | TestEachConsumerOfUnchangedWorkStartsOnItsNamedResult / - / treatment | GAP |  | text @500 |
| v-merge-ordinary (no result) | TestATesterStartsOnTheReportWhileTheMergeWaitsForItsPass / - / treatment | GAP |  | text @2280 |
| v-merge-ordinary (no result) | TestOnlyTheTaskAMergeTaskDeliversIsToldToPrepareItsPullRequest / - / treatment | GAP |  | text @430 |
| v-new-work-combined (no result) | TestWithdrawDefectAnswersEachCase / - / control_case fault 8 | GAP |  | negative_control @740 |
| v-workflow-upgrade-combined (no result) | TestComposedWorkflowsLive / readers / treatment | GAP |  | text @757 |
| v-workflow-views-combined (no result) | Plan opens only the addressed task and lists each run of its steps @phone / - / treatment | GAP |  | text @66 |
| v-workflow-views-combined (no result) | a child whose work finished and whose production check has no pass reads unverified on its parent and its own pages / - / treatment | GAP |  | text @143 |
| v-workflow-views-combined (no result) | - / - / treatment | GAP |  | text @143 |
| v-agent-failures (no result) | TestARunOutWorkerTellsItsArchitectOnceAndAFailingRootArchitectTellsTheControllerNothing / - / treatment | REPLACED | TestARunOutWorkerTellsItsArchitectAndAFailingRootArchitectTellsTheControllerOnce  [//packages/daemon/internal/daemon:daemon_test_shard_3] packages/daemon/internal/daemon/controller_topic_test.go:35 | text @1074 |
| v-agent-failures-combined (no result) | TestARunOutWorkerTellsItsArchitectOnceAndAFailingRootArchitectTellsTheControllerNothing / - / treatment | REPLACED | TestARunOutWorkerTellsItsArchitectAndAFailingRootArchitectTellsTheControllerOnce  [//packages/daemon/internal/daemon:daemon_test_shard_4] packages/daemon/internal/daemon/controller_topic_test.go:35 | text @1074 |
| v-engine-controller-feeds-combined (no result) | TestAQueuedControllerNoticeOfAKindNoLongerSentIsSettledUnsent / - / treatment | REPLACED | TestAQueuedNoticeOfAKindNoLongerSentIsSettledUnsent  [//packages/daemon/internal/daemon:daemon_test_shard_55] packages/daemon/internal/daemon/outbox_integration_test.go:901 | text @134 |
| v-engine-exhausted-outage (no result) | TestARunOutWorkerTellsItsArchitectOnceAndAFailingRootArchitectTellsTheControllerNothing / - / treatment | REPLACED | TestARunOutWorkerTellsItsArchitectAndAFailingRootArchitectTellsTheControllerOnce  [//packages/daemon/internal/daemon:daemon_test_shard_60] packages/daemon/internal/daemon/controller_topic_test.go:35 | text @215 |
| v-engine-exhausted-outage-combined (no result) | TestARunOutWorkerTellsItsArchitectOnceAndAFailingRootArchitectTellsTheControllerNothing / - / treatment | REPLACED | TestARunOutWorkerTellsItsArchitectAndAFailingRootArchitectTellsTheControllerOnce  [//packages/daemon/internal/daemon:daemon_test_shard_61] packages/daemon/internal/daemon/controller_topic_test.go:35 | text @215 |
| v-merge-ordinary (no result) | TestNamedMergeCompletesUnchangedWorkWithoutAPull / - / treatment | REPLACED | TestPlanDependencyAMergingPassWithNoCommitReleasesReadinessAndAdmission  [//packages/envoy/internal/dispatch/api/tests/asks:asks_test_shard_1] packages/envoy/internal/dispatch/api/tests/asks/plan_dependency_graph_test.go:1682 | text @430 |
| v-notice-escalates (no result) | TestARunOutWorkerTellsItsArchitectOnceAndAFailingRootArchitectTellsTheControllerNothing / - / treatment | REPLACED | TestARunOutWorkerTellsItsArchitectAndAFailingRootArchitectTellsTheControllerOnce  [//packages/daemon/internal/daemon:daemon_test_shard_15] packages/daemon/internal/daemon/controller_topic_test.go:35 | text @252 |
| v-finish-step (no result) | TestComposedWorkflowsLive / - / treatment | WRONG_ROW |  | run @0 |
| v-production (no result) | TestGeneratedProductionFollowsEachProtectedMerge / - / treatment | WRONG_ROW |  | text @0 |
| v-production (no result) | TestGeneratedProductionChecksTheVerifiedProtectedDelivery / - / treatment | WRONG_ROW |  | text @0 |
| v-public-take (no result) | TestComposedWorkflowsLive / - / treatment | WRONG_ROW |  | run @0 |
| v-refusal-combined (no result) | TestIndependentReviewsAndJoinedChecksAttestTheirNamedInputs / - / treatment | WRONG_ROW |  | text @1166 |
| v-done | TestAVerifiedCloseWaitsForTheProductionCheckOfEachMerge / - / treatment | COVERED | TestAnIssueClosesOnlyAfterItsNextChangeMergesAndItsChecksPassAtThatMerge, TestAnAfterMergeResultCountsOnlyAtACommitThatHoldsTheMerge | text @512 |
| v-done | TestARequiredProductionCheckHoldsVerifiedChildClose / - / treatment | COVERED | TestAnAfterMergeCheckWithNoPassHoldsTheClose, TestAnIssueClosesOnlyAfterItsNextChangeMergesAndItsChecksPassAtThatMerge, TestTheCloseStateListsEveryBlockerInRuleOrder | negative_control @0 |
| v-engine-run-epoch | TestEachCheckOfMayIStartRefusesOnItsOwn / - / treatment | COVERED | TestAStopAfterALaunchIsBoundRefusesThatLaunchAfterTheIssueResumes, TestATaskPromptTheDaemonRefusesReachesNoAgent, TestTaskDeliveryNeedsDurableProcessAndSessionCustody | text @171 |
| v-new-work | TestWithdrawDefectAnswersEachCase / - / control_case fault 8 | COVERED | TestAPersonsDoneEndsARequestOfAPersonOnlyAsItsAsker, TestWithdrawDefectAnswersEachCase | text @1455 |
| v-pull-attestation | TestTheOutboxPublishesTheSavedPullAttestation / - / treatment | COVERED | TestAnAttestationReachesDispatchWithEveryField, TestAVerdictIsStoredUnderTheAttestedTasksPullRequestAtItsPassedHead | text @116 |
| v-pull-attestation | TestNativePullAttestationReplayKeepsTheFirstSavedRequest / - / treatment | COVERED | TestTheBootQueuesAgainAnAttestationThatNamesItsRun, TestTheBootQueuesTheAttestationsOfOpenRuns | text @0 |
| v-pull-attestation | TestNativeAttestationKeepsTheSettledDecisionForEachInput / - / treatment | COVERED | TestTheLaterVerdictOfOneAttemptIsTheOneDispatchHolds, TestAVerdictIsStoredUnderTheAttestedTasksPullRequestAtItsPassedHead | text @75 |
| v-refusal | TestIndependentReviewsAndJoinedChecksAttestTheirNamedInputs / - / treatment | COVERED | TestAttestingReplacesAnAgentWhoWroteAnEarlierInput, TestSelectedCustomRolesAttestTheImplementation | text @1166 |
| v-unplanned-takeover | TestComposedWorkflowsLive / - / treatment | COVERED | TestComposedWorkflowsLive | run @0 |
| v-workflow-handover | TestComposedWorkflowsLive / - / treatment | COVERED | TestComposedWorkflowsLive | run @0 |
| v-composed-reader-refusal | TestComposedWorkflowsLive / readers / treatment | GAP |  | text @486 |
| v-engine-tree-removal | TestTheDaemonSchemaHoldsNoTreeState / - / treatment | GAP |  | text @112 |
| v-event-progress | TestJoiningModelTotalsRetriesAfterTheFirstCallersBoundEnds / - / control_case fault 7 | GAP |  | negative_control @244 |
| v-experiment | TestEachFixedGroupDeliversItsAcceptedRevisionOnce / - / control_case fault 5 | GAP |  | negative_control @246 |
| v-finished-records | T1b and T2b of IssueHistory.test.tsx (#13847: History links each run and handoff only to its readable session; others plain text, never requested) / - / treatment | GAP |  | text @57 |
| v-finished-records | - / - / treatment | GAP |  | run @237 |
| v-merge-group-check | TestMergeGroupCIAndDispatchResultsAreIndependent / - / control_case fault 1 | GAP |  | negative_control @0 |
| v-merge-group-check | TestMergeGroupCIAndDispatchResultsAreIndependent / - / control_case fault 2 | GAP |  | negative_control @96 |
| v-pull-attestation | TestTheSourceDaemonCanPublishAPrivateOutsideReview / - / treatment | GAP |  | text @168 |
| v-steps | TestTheDefaultPlansMergerAndRetroWaitForAcceptance / - / control_case fault 7 | GAP |  | negative_control @210 |
| v-steps | TestSelectedCustomRolesAttestTheImplementation / - / control_case fault 12 | GAP |  | negative_control @409 |
| v-workflow-upgrade | TestComposedWorkflowsLive / readers / treatment | GAP |  | text @757 |
| v-workflow-views | Plan opens only the addressed task and lists each run of its steps @phone / - / treatment | GAP |  | text @66 |
| v-workflow-views | a child whose work finished and whose production check has no pass reads unverified on its parent and its own pages / - / treatment | GAP |  | text @143 |
| v-workflow-views | - / - / treatment | GAP |  | text @143 |
| v-pull-attestation | TestNativeReviewPublishesTheAssignedPullAttestationLive / - / treatment | OPEN_PR | #18412 da38751f9f94, #22011 63d44a4bed52, #22328 8e7a95862978 | text @168 |
| v-pull-attestation | TestPullAttestationsKeepTheSettledDecisionForEachInput / - / treatment | OPEN_PR | #18412 da38751f9f94, #22011 63d44a4bed52, #22328 8e7a95862978 | text @0 |
| v-stop-resume | TestAPersonsApprovalOfAStoppedRootIsKeptForTheArchitectOfItsPersonsTodo / - / treatment | OPEN_PR | #18353 493a94532a44 | text @529 |
| v-engine-close-basis | TestAVerifiedCloseWaitsForTheProductionCheckOfEachMerge / - / treatment | REPLACED | TestAnIssueClosesOnlyAfterItsNextChangeMergesAndItsChecksPassAtThatMerge  [//packages/envoy/internal/dispatch/api/tests/issues:issues_test] packages/envoy/internal/dispatch/api/tests/issues/issue_close_next_change_test.go:35 | text @131 |
| v-event-progress | TestDeliveredEndRecoveryRequiresACompleteStepList / - / treatment | REPLACED | TestDeliveredEndRecoveryRequiresACompleteRunList  [//packages/daemon/internal/daemon:daemon_test_shard_90] packages/daemon/internal/daemon/late_count_recovery_test.go:731 | text @185 |
| v-image-drift | TestPodUpdateAReportWithNoFinalAnswerHoldsItsRunUntilTheEndOfItsTurn / - / treatment | REPLACED | TestALaunchKeepsThePodWhileItsOwnLastRunOwesTheEndOfATurn  [//packages/daemon/internal/daemon:daemon_test_shard_110] packages/daemon/internal/daemon/round_record_one_target_test.go:81 | text @1028 |
| v-live-step-records | TestComposedWorkflowsLive / - / treatment | REPLACED | TestComposedWorkflowsLive review-pass-first, review-pass-merge-only, review-pass-ci-ok, review-pass-ci-ok-after-merge [//packages/daemon/internal/daemon:composed_review_pass_first_test //packages/daemon/internal/daemon:composed_review_pass_merge_only_test //packages/daemon/internal/daemon:composed_review_pass_ci_ok_test //packages/daemon/internal/daemon:composed_review_pass_ci_ok_after_merge_test] packages/daemon/internal/daemon/composed_workflows_live_test.go:35 | text @307 |
| v-steps | TestPlanTwinsStartOnTheReportedRevisionOrOnTheProtectedDelivery / - / control_case fault 4 | REPLACED | TestPlanTwinsStartOnTheReportedRevisionOrOnTheProtectedDelivery  [//packages/envoy/internal/dispatch/api/tests/asks:asks_test_shard_2] packages/envoy/internal/dispatch/api/tests/asks/plan_dependency_graph_test.go:1274 | negative_control fault 4 @-1 |
| v-stop-resume | TestFreshSpecApprovalLeavesTheRootParkedUntilThePersonsTodo / - / treatment | REPLACED | TestAStoppedRootNeedsAnAuthorizedTodoEvenAfterSpecApproval  [//packages/daemon/internal/admit:admit_test_shard_4] packages/daemon/internal/admit/issue_stop_test.go:846 | text @529 |
| v-image-drift | TestPodUpdateBackgroundNoReportAtAllHoldsTheRound / - / treatment | WRONG_ROW |  | text @1028 |
| v-nested | TestComposedWorkflowsLive / - / treatment | WRONG_ROW |  | run @1038 |
| v-proof-selection | TestComposedWorkflowsLive / - / treatment | WRONG_ROW |  | text @0 |
| v-pull-attestation | TestPullAttestationRefusesARepositoryWithAnExtraPathSegment / - / treatment | WRONG_ROW |  | negative_control @527 |
