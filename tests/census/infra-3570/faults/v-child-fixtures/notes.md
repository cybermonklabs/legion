# Child fixture comparison

The migration diff at `a7537aa6^2..a7537aa6` and the archived Bazel run at `ba5f4cfa1bd2` identify 53 original roots and two supplements.
The archived test XML and verbose test log contain the same 283 descendant paths.
The 283 comprise 262 leaves, 20 named groups and the outer `register_gate's reads` wrapper.
The wrapper appears once in both records and has 149 descendants of its own: 137 leaves and 12 groups.
The reported count of 263 leaves would count the wrapper among the leaves. No additional leaf name appears in either record.

Four of the 53 original roots come from the migration diff outside the 51-root historical run. They are `TestAHeldChildOfALingeringTreeReentersOnItsOwnLaterTodo`, `TestAReadmissionWhileTheReviewersOwedStartIsUndeliveredReadsTheChildsTasksAndQueuesNoStart`, `TestAReviewerReceivesItsTaskAndMessageWhilePodReplacementIsPaced` and `TestNativeReconcileStartsUnrelatedWorkWhileProductionIsPending`.
Three separately named comparison roots are outside those 55: `TestAControllersTodoOfAStoppedChildTheReconcileReadPastALaterStatusEditResumesItOnce`, `TestALostBacklogMoveStopsTheIssueWhenTheIntakeGivesUpItsEvent` and `TestARootsResumeStartsNoDescendantAndAChildsOwnTodoResumesIt`.

The `none` rows in the census keep the original paths, including those whose current counterpart uses a different assertion. Each such row points to its archived source, the approved requirement or verification block and the current test case. This comparison proposes a change to v-child-fixtures at version 165. It leaves the approved check and its protected repeat in force. The archived run and the separate comparison at `617db7a92a6e` supply historical identities. Development results come from named Go events on the correction revision.

## Retained test names with changed assertions

The current child-start tests check admitted and in-progress status, a queued or resumed architect claim, and the release or readmission fence that controls the first process launch. Their former phase assertions name positional planning, which the task workflow no longer enters just to start an architect. Requirements 31 and 42 at version 203

The pause tests check that live workers keep their sessions, that held work survives restart, and that Resume publishes the held role message once and leaves its original process in place. `TestPauseHoldsAcrossRestart` waits for the outbox row to settle and checks the accepted publication after advancing the clock. Fault 38 sends a second copy. Requirements 20, 36 and 39 at version 203

`TestProjectReleaseWaitsForAPodUpdateSweepInFlight` preserves release ordering while the current product reports deletion without inspecting the workspace. `TestTheGenerationBoundsUpgradeLetsTheSettleEndAStaleRun` preserves the migration assertion and checks that the daemon refuses the old positional move after the native import. The census includes the zero-workspace-read and authorized native return controls. Image drift verification at version 165 · Workflow upgrade verification at version 165

### Product gap

`TestAControllersTodoOfAStoppedChildTheReconcileReadPastALaterStatusEditResumesItOnce` retains the direct controller input. The historical fixture also replays a committed daemon-authored Todo with `role=controller` in the stored asker and no person. `packages/daemon/internal/daemon/task_reconcile.go:2366` and `:2698` restrict that recovery path to a person identified in the asker, leaving the old input without the historical child resume. The native test at `packages/daemon/internal/daemon/issue_reconcile_test.go:911` exercises a direct controller status event and cannot stand for the stored-proxy case. Requirement 20 · Requirement 53

## Design-gate registration

`TestTheRetiredGateRouteRefusesEveryArchivedRegistration` sends every archived registration request through the daemon HTTP router with the original issue, document and basis identifiers, versions, and reason. Its Dispatch stand-in has the corresponding reviews, actors and document ownership. Each of the 137 leaves checks `410 ROUTE_REMOVED`, no Dispatch call, and no committed fact, outbox row or gate. The archived paths whose names contain a comma map to current paths without the comma because the census uses it to separate subtests.

`TestSelectedTaskTakesOnlyAPersonsDesignApprovalOrItsCarry` takes the same approval maker inputs through Dispatch and checks the grant or refusal and stored attempts. The frozen-version cases exercise document ownership and version selection. `TestSelectedTaskWaitsForFirstApprovalOfItsCitedSpecVersion` runs a real person's first approval through the open request. It checks that the cited version admits the same task only after the answer commits. These are the successors for approval-based authorization under Requirement 37 and the approved gate and approval observations. Faults 8, 9 and 34–36 exercise the retired reply and its lack of effects. Faults 15–26 exercise Dispatch's approval decisions.

## Re-parent seed

`TestTheReparentSeedTellsTheRootItStaysItsOwnTreeWithNoDispatchRead` serves each of the eleven archived parent approval inputs and drives the same re-parent seed. Each leaf checks zero Dispatch calls and one exact own-tree message to each recipient after delivery and after replay. Faults 10, 11, 33 and 37 exercise the read, obsolete instruction, replay identity and parent-tree delivery. The own-tree message uses the no-gate behavior from Requirement 37 and v-approval-basis at version 165. The product change describes why that seed has no approval read. [Pull request 18784](https://github.com/cybermonklabs/legion/pull/18784)

The fixtures decode the archived requirement and verification blocks through the current Dispatch client before exercising retirement. Fault 39 consumes a byte of the request body before returning 410. `TestTheReparentSeedTellsTheNewParentTreeRootOnce` separates the immediate parent from the root of its tree and checks the root's message after delivery and replay. Fault 40 sends the notice to the immediate parent.

## Child admission and actionable notice

`TestAChildsStartTellsNoArchitectAboveIt` exercises working and failed immediate parent architects. Both cases check the recorded child admission, one launch, initial catch-up and no routine ancestor notice or phase wait. Fault 12 restores the routine notice. `TestAChildArchitectsRepeatedFailureReachesItsImmediateParent` checks that an actionable failure still goes to the immediate parent. Fault 32 suppresses it. Infrastructure issue 8378, Requirement 2 at version 13 · Requirement 62 at version 203

## Failure hour and re-parent

`TestAChildsArchitectWhoseLaunchesSpendTheHoursBudgetIsResumedOnItsSessionWhenTheFailureHourEnds` checks the retained session, the new hour's retry budget and the case where the timer never fires. `TestAChildArchitectResumesAtItsOriginalFailureHourAfterRestartAndReparent` checks the failure hold across boot, moves the child to a new parent while the failure still needs action, then observes the timer and recovery. Faults 13 and 27–28 exercise a lost retry, a restarted deadline and a stale recipient. Requirements 42, 49 and 62 at version 203

The initial loss and subsequent refused launch use distinct measured times. The restored hold uses the initial loss. Fault 41 sets the deadline from the later refusal.

## Former Stop and authorized status moves

`TestTheFormerStopLeavesTheSelectedDispatchTaskUnchangedBeforeLaunch` checks the unknown task, selected task and replay separately. Each request returns `410 ROUTE_REMOVED` without changing Dispatch workflow, launch custody, architect claim or local stop. The Backlog case observes the committed person event and preserved selection before launch. The Todo case observes a later person event and one first launch under the original task key. Faults 14 and 29–31 exercise the retired reply, unauthorized close through that route and failure to record the supported stop or release. v-retire-task-stop at version 165 · Requirement 36 at version 203

## Additional lost Backlog move

`TestBacklogStopTheGiveUpsReadTakesTheStatusALostEventSet/a_person's_backlog` compares a missed Backlog event to a delivered one and checks there is no write. `TestEachWakeReadsWhatItsLossOwes/the_give-up_and_gap` checks the affected issue row and stop proof, zero listings and no unrelated history read. Those cases exercise the approved current-facts recovery in place of the old single read and generic repair log. v-engine-replay at version 165

## Run evidence

`inventory.tsv` holds one row for each pair of an original path and a current case: 612 rows for the 53 original roots and their 283 archived descendant paths, and one row for each supplement.
A kept path names itself, and a replaced path names each current case of its census row.
The rows also name the current subtests of successor tests that a root maps to, and the two subtests of `TestAReviewerReceivesItsTaskAndMessageWhilePodReplacementIsPaced` from the migration diff.
The three comparison roots are not in it.
`scripts/e2e/evidence-inventory.py` matches each row to a passing case in the build-service runs of one named commit, as `scripts/e2e/docs/evidence-inventory.md` says.
It refuses every run whose record or build events name another commit before it reads a test result, and reports a cached target or a second Bazel attempt.
Faults 2, 3 and 42 each remove one required case from the fixture run, and fault 43 moves that run to `617db7a92a6e`: the complete-run test fails on that case or on the commit.
Faults 44–47 make the checker accept an absent case, another commit, a cached result or a second attempt: the test of that refusal fails.

//scripts:evidence_test runs on the build service, each with --nocache_test_results:

- treatment 20270102T112849Z-67e6274b51fa-b0d0 at 67e6274b51fa: exit 0, 77 tests OK, no Expect matches; artifacts sha256 663b5447aa5a1b3799260cc18e151b14ecb2f77623e6bc571be31a3600e6d53e

- control 2 20270102T112857Z-e6161ce55c91-e87b at e6161ce55c91 (infra-3570/child-evidence-fault-2): exit 3, `test_the_complete_run_at_the_repair_revision_passes` fails at "o42.1 TestPauseHoldsAcrossRestart is MISSING in 20270102T120000Z-cccccccccccc-f1x7, not PASS"; artifacts sha256 cec2fb2691abf20191fc269925cd51fc14cd825b7e3708028b521742eeef1294

- control 3 20270102T112900Z-f94a1e2d8868-ef0b at f94a1e2d8868 (infra-3570/child-evidence-fault-3): exit 3, `test_the_complete_run_at_the_repair_revision_passes` fails at "s1.1 TestAWaitingChildArchitectStartRunsAfterReadmissionWithoutARefRequest is MISSING in 20270102T120000Z-cccccccccccc-f1x7, not PASS"; artifacts sha256 c8b02dc8059f1bcce3c82f0c9432c4863b5295757230c5c52f899a945498e54a

- control 42 20270102T112905Z-d694a5d9fb5f-03b2 at d694a5d9fb5f (infra-3570/child-evidence-fault-42): exit 3, `test_the_complete_run_at_the_repair_revision_passes` fails at "s2.1 TestTaskAdmissionGrantWakesCurrentIssueAfterCommit is MISSING in 20270102T120000Z-cccccccccccc-f1x7, not PASS"; artifacts sha256 cddc37d86cdd5568e5d30e27738a7909cf95ce2d329377105696b1b106a171a6

- control 43 20270102T112909Z-54a8d1dc8627-9f46 at 54a8d1dc8627 (infra-3570/child-evidence-fault-43): exit 3, `test_the_complete_run_at_the_repair_revision_passes` fails at "test_run.commit 617db7a92a6e37597222da0f251469517f7f6098 is not the named revision cccccccccccccccccccccccccccccccccccccccc"; artifacts sha256 53b8fbf7f791a6e553b6b49e0572603b1d6cc7bc5ab21b97182f85a03f614115

- control 44 20270102T112912Z-a5a1d857b42c-82a8 at a5a1d857b42c (infra-3570/child-evidence-fault-44): exit 3, `test_a_run_without_pause_holds_across_restart_fails_on_that_original` fails at "o42.1 TestPauseHoldsAcrossRestart is PASS in 20270102T120000Z-cccccccccccc-f1x7, not MISSING"; artifacts sha256 b17840b6a086f5e6f2e7608cc716feeec7c88825c85db6a53faa20ad1c4fca22

- control 45 20270102T112918Z-6f4d884046dc-5750 at 6f4d884046dc (infra-3570/child-evidence-fault-45): exit 3, `test_a_run_of_the_comparison_revision_is_refused_before_any_result_is_counted` fails at "the checker counted results of a run at another revision"; artifacts sha256 69a80de43748c1624b40b14376a0f4139b56ced05e0970a0f78029922a801835

- control 46 20270102T112920Z-f12370bf5f5d-91cd at f12370bf5f5d (infra-3570/child-evidence-fault-46): exit 3, `test_a_cached_target_is_refused` fails at "o02.1 TestAChildsArchitectFirstStartWaitsForItsTreeToRunAgain is PASS in 20270102T120000Z-cccccccccccc-f1x7, not CACHED"; artifacts sha256 891c58faa8ab3262b450909539bdccb97d69559c2fae30f70904a1461bf263b7

- control 47 20270102T112923Z-3dc7a8ad58d5-cf58 at 3dc7a8ad58d5 (infra-3570/child-evidence-fault-47): exit 3, `test_a_target_bazel_attempted_twice_is_refused` fails at "o02.1 TestAChildsArchitectFirstStartWaitsForItsTreeToRunAgain is PASS in 20270102T120000Z-cccccccccccc-f1x7, not RETRIED"; artifacts sha256 aab4ac6d5eba697937bed5493be17488e768a24df92498ef04d525bd71516618

An uncounted shakedown ran both inventory targets with `-test.run` naming the 69 inventory tests at 7ac5387e8cf0, before the last repair commits.
Its run 20270102T110548Z-7ac5387e8cf0-82f0 has one attempt per target and no cached result, and the checker passed 614 of 614 rows.
The counted run is at the final repair head, 981a3f8a3be31eae0c477347799d6a083aacd516.
It ran both inventory targets with `-test.v` and `-test.run` naming the 69 inventory tests, and with --nocache_test_results.
Its run is 20270102T120850Z-981a3f8a3be3-4806, exit 0.
The build events name COMMIT_SHA 981a3f8a3be3 and hold one test result for each target: run 1, shard 1, attempt 1, PASSED, not cached, with an attempt count of 1.
The run record's sha256 is 39d12723b1ad7e864be6a94a4c76c096d5422842628b3686da5e2295681cdfd5.
The sha256 of its artifacts is b3cb8fd906426f6b4474be93ce509c5756e2fb8e813efe7c2b6daa90b104ee4e, the digest that the run record names.
With `inventory.tsv` of sha256 e8e175273f3b20366cc96a9519c37b0379dbf74b4d615dbd1bc34cb9728763bb, `evidence-inventory.py --revision 981a3f8a3be31eae0c477347799d6a083aacd516` passed 614 of 614 rows, with no row MISSING, FAIL, SKIPPED, CACHED or RETRIED.
Every row of each of the 53 originals and the two supplements passed.

## Assertion comparison, root by root

This section compares the assertions of the original tests at `a7537aa6` with those the current tests keep at the repair head.
Verdicts: `same` keeps every original assertion (added or stronger checks are named); `changed` checks a different thing under the same name; `replaced` names a successor case; `retired` checks the removal of the route.
"Map line N" is line N of `tests/census/infra-3570/v-child-fixtures.tsv`, whose line 1 is the header.
The section on `617db7a92a6e` at the end gives historical identity only and no verdict.

### The 55 required roots

#### How the list was rebuilt

The migration diff changes 48 `*_test.go` files: 47 in `packages/daemon/internal/daemon/` and `packages/daemon/internal/store/claims_statements_test.go`.
The diff changes the body of 42 daemon test functions that keep their names at `a7537aa6`.
It also renames one test: `TestAReadmissionWhileTheReviewersOwedStartIsUndeliveredStartsTheReviewerAgain` becomes `TestAReadmissionWhileTheReviewersOwedStartIsUndeliveredReadsTheChildsTasksAndQueuesNoStart`, which is among the 42.
It also changes `TestEveryStoreStatementThatReadsClaimsUsesItsIndex` at `packages/daemon/internal/store/claims_statements_test.go:321`, which is in the store package and is not a root of this group.
Eleven more roots come from the archived 51-name filter: the diff leaves their own lines unchanged and changes the helpers or fixtures they call.
For TestARetryQueuedBeforeAStopTakesNoWorkAfterTheResume the diff adds only a doc comment after its closing brace and changes its helpers.
Forty-two plus eleven gives the 53 original roots; the two supplements give 55.
This matches the inventory above: 53 originals, two supplements and 283 descendant paths.
Four of the 53 are outside the archived 51-root run; the table marks them "not archived".
These diff files hold no root and change only helpers: `claims_trace_test.go`, `goal_check_lifecycle_test.go`, `pause_task_launch_test.go`, `podupdate_test.go`, `readmission_failure_window_test.go`, `repository_correction_rerun_test.go`, `repository_correction_test.go`, `retire_eviction_parity_test.go`, `root_hears_main_paths_test.go`, `stopped_snapshot_merge_test.go`, `who_approved_register_test.go` and `writer_barrier_test.go`.

Entry kinds in the table: D = the diff changes the test body; H = the diff changes only its helpers or fixtures; S = supplement.

| # | Root | Kind | `a7537aa6` file:line | Map lines | Verdict |
|---|------|------|----------------------|-----------|---------|
| 1 | TestABootBuildsMachinesForLiveClaimsOnly | H (claim tracer in `claims_trace_test.go`) | boot_live_claims_test.go:15 | bazel 2 | same |
| 2 | TestAChildsArchitectFirstStartWaitsForItsTreeToRunAgain | D | child_architect_linger_wait_test.go:24 | bazel 4; none 83–86 | changed |
| 3 | TestAChildsArchitectsSessionEndsAtTheOwnersBacklogAndItsRerunResumesIt | D | child_architect_backlog_test.go:43 | bazel 6; none 87 | same |
| 4 | TestAChildsStartTellsTheArchitectAboveItOnce | D | child_architect_doors_test.go:325 | none 88–90 | replaced |
| 5 | TestADaemonRestartMakesNoGitHubCallsBeyondItsCount | D | restart_github_calls_test.go:97 | bazel 9 | same |
| 6 | TestADroppedFirstTaskIsAnsweredToItsPluginAndPromptedOnce | D | claim_task_test.go:55 | bazel 10 | same |
| 7 | TestAFailAfterAVerifiedCloseReachesOnlyTheParentArchitectThatOwnsItsRemedy | H (late-fail rig) | closed_check_failed_delivery_test.go:258 | bazel 11 | same |
| 8 | TestAFailedSubArchitectIsRetriedWithFreshBudgetsAtTheChildsNextPhaseStart | D | child_architect_revive_test.go:23 | none 92 | replaced |
| 9 | TestAHeldChildOfALingeringTreeReentersOnItsOwnLaterTodo | D, not archived | arm1_lingering_root_todo_test.go:15 | bazel 12 | same |
| 10 | TestAKeyedAgentsLookTaskEndsOnItsClaimWhenItsIssueRunsAgain | D | workflow_claim_writers_test.go:21 | bazel 13 | same |
| 11 | TestALabelOnlyListingLeavesAHeldChildOfALingeringTreeAsItStood | H (listing proof rig) | native_listing_held_proof_test.go:179 | bazel 14 | same |
| 12 | TestALaunchBeforeTheFirstSweepWritesABreakingRoundsReasonsAgain | D | podupdate_drift_kinds_test.go:637 | bazel 15 | same (strengthened) |
| 13 | TestAPauseWithNoIdleReleaseResumesTheWorkflowsWorkAndNoBackloggedIssue | D | pause_no_release_test.go:15 | bazel 16; none 94 | changed |
| 14 | TestAPersonsStopOfTheParentHoldsAChildItsArchitectParkedUntilTheChildsOwnTodo | D | child_architect_backlog_test.go:115 | bazel 17 | changed |
| 15 | TestAQueuedPauseWaveIsPacedOnlyAtAConfiguredRate | D | pause_checks_test.go:225 | bazel 18 | same |
| 16 | TestAReadmissionWhileTheReviewersOwedStartIsUndeliveredReadsTheChildsTasksAndQueuesNoStart | D (rename), not archived | readmission_owed_start_test.go:16 | bazel 19 | same |
| 17 | TestAReadmittedRootsCatchUpReadsFromItsReadmission | D | awaiting_catchup_test.go:1461 | bazel 20 | same |
| 18 | TestARecordedChildsStatusOnlyTodoStillOwesItsPass | D | first_child_adoption_test.go:98 | bazel 21 | same |
| 19 | TestAReplacedPhaseWorkerGetsItsUnfinishedTaskOnceWhenItsNewProcessIsReady | D | podupdate_ready_task_test.go:232 | bazel 22; none 95 | changed |
| 20 | TestARepositoryCorrectionSettlesItsRecordedTargetAfterRestart | D | podupdate_repository_test.go:621 | bazel 23; none 96 | same |
| 21 | TestARetainedEventKeepsTheSessionFenceOfItsActor | D | retained_event_test.go:91 | bazel 24 | same |
| 22 | TestARetiredClaimIsRetriedAfterARestart | H (claim tracer in `claims_trace_test.go`) | claims_boot_reads_test.go:140 | bazel 25 | same |
| 23 | TestARetryQueuedBeforeAStopTakesNoWorkAfterTheResume | H (stop and resume helpers) | issue_stop_old_start_test.go:57 | bazel 26 | changed |
| 24 | TestAReviewerReceivesItsTaskAndMessageWhilePodReplacementIsPaced | D, not archived | reviewer_pod_test.go:45 | bazel 27 | same |
| 25 | TestARoleMessageThePauseHeldForARoleItStoppedIsDeliveredOnceAfterTheResume | D | pause_held_role_message_test.go:21 | bazel 28; none 97 | same |
| 26 | TestARoleMessageThePauseHeldForARoleItStoppedSurvivesASecondPauseBeforeTheRoleIsBack | D | pause_held_role_message_test.go:126 | bazel 29; none 98 | same |
| 27 | TestARoleMessageThePauseHeldForARoleItStoppedSurvivesASecondPauseWhoseStopItsResumeCancels | D | pause_held_role_message_test.go:198 | bazel 30; none 99 | changed |
| 28 | TestARoleMessageThePauseHeldForARoleItStoppedSurvivesTheGapBetweenItsReadyAndItsRoleClaim | D | pause_held_role_message_test.go:89 | bazel 31; none 100 | same |
| 29 | TestAStaleIssueTheCatchUpMadeLevelIsNotOwedAgain | H (`deliver`) | issue_reconcile_test.go:1008 | bazel 33 | same |
| 30 | TestAStartQueuedBeforeAStopTakesNoWorkAfterTheResume | H (stop and resume helpers) | issue_stop_old_start_test.go:17 | bazel 34 | same (extended) |
| 31 | TestAnArchitectStopsTheSelectedDispatchTaskBeforeLaunch | D | stop_before_first_step_test.go:14 | none 102 | retired |
| 32 | TestAnOlderPriorityEventDeliveredAgainLeavesTheNewerPriority | D | gateway_class_booted_test.go:455 | bazel 36 | same (strengthened) |
| 33 | TestAnUpdateAnswerBeforeTheTurnFrameKeepsTheTaskOwed | D | podupdate_ready_task_test.go:327 | bazel 37 | same |
| 34 | TestAnUpdateAnswerRemainsUnfinishedAfterTheRoundEnds | D | podupdate_ready_task_test.go:301 | bazel 38 | same |
| 35 | TestClearedGenerationPublishesTheEmptySetPerIssue | D | design_gates_publish_test.go:510 | bazel 40 | same |
| 36 | TestEachReaderOfWhoApprovedTakesOnlyAPersonsApprovalOrItsCarry | H (`registerGateRows`, `reconcile`) | who_approved_readers_test.go:125 | bazel 41; none 103–265 | changed |
| 37 | TestEveryDoorStartsTheChildsArchitect | D | child_architect_doors_test.go:277 | bazel 43; none 266–267 | same (extended) |
| 38 | TestFirstTaskLaunchRespectsTheClaimStop | D | task_launch_readmission_test.go:85 | bazel 44 | same |
| 39 | TestGateChangeQueuesItsDispatchPublication | D | design_gates_publish_test.go:393 | bazel 48 | same |
| 40 | TestNativeCloseRecoveryUsesPriorAdmissionAndCurrentMembership | D | native_close_membership_test.go:25 | bazel 49 | same |
| 41 | TestNativeReconcileStartsUnrelatedWorkWhileProductionIsPending | D, not archived | task_production_unrelated_start_test.go:16 | bazel 50 | same |
| 42 | TestPauseHoldsAcrossRestart | D | pause_checks_test.go:566 | bazel 51; none 268 | changed |
| 43 | TestPlanVersionCanDeleteOnlyReader | D | tasks_unattested_test.go:39 | bazel 52 | same |
| 44 | TestProjectReleaseSettlesTheRecordOfALaunchRefusedAfterRoundPodEnds | H (`wantSettledByTheRelease`) | project_release_settle_test.go:136 | bazel 53 | same |
| 45 | TestProjectReleaseSettlesTheRecordOfARoundCallThatRanOut | H (`wantSettledByTheRelease`) | project_release_settle_test.go:153 | bazel 54 | same |
| 46 | TestProjectReleaseWaitsForAPodUpdateSweepInFlight | D | project_release_settle_test.go:260 | bazel 55; none 269 | changed |
| 47 | TestTheBootAppliesAPersonsAnswerThatWaitedInDispatch | D | boot_missed_answer_test.go:20 | bazel 58 | same |
| 48 | TestTheBootGivesNoSlotToARootItCatchesUpBeforeItsCatchUpEnds | D | boot_catch_up_hold_test.go:22 | bazel 59 | same |
| 49 | TestTheDaemonStopsItsTaskConfirmationBeforeClosingItsStore | D | tasks_attestation_test.go:266 | bazel 60 | same |
| 50 | TestTheGatewayClassFollowsALivePriorityChangeOfARunningRoot | H (logged event helper) | gateway_class_booted_test.go:442 | bazel 62 | same |
| 51 | TestTheGatewayClassFollowsEachPriorityChangeBooted | D | gateway_class_booted_test.go:488 | bazel 63 | same |
| 52 | TestTheGenerationBoundsUpgradeLetsTheSettleEndAStaleRun | D | generation_bounds_upgrade_test.go:22 | bazel 64; none 270 | changed |
| 53 | TestTheResumeLetsAnArchitectOnlyPodsOpenRoundReleaseItsCleanDisk | D | pause_checks_test.go:775 | bazel 66; none 271 | same |
| 54 | TestAWaitingChildArchitectStartRunsAfterReadmissionWithoutARefRequest | S | child_architect_branch_order_test.go:11 | bazel 35; none 101 | changed |
| 55 | TestTaskAdmissionGrantWakesCurrentIssueAfterCommit | S | task_admission_cutover_test.go:77 | bazel 57 | same (extended) |

Totals: 41 `same`, 11 `changed`, 2 `replaced`, 1 `retired`.

#### Cross-check against the map

Every one of the 55 roots is in the map.
Fifty-two roots have a `bazel treatment` row under their own name.
Three roots appear only in `none treatment` rows, because the head has no test under their name: TestAChildsStartTellsTheArchitectAboveItOnce (map lines 88–90), TestAFailedSubArchitectIsRetriedWithFreshBudgetsAtTheChildsNextPhaseStart (map line 92) and TestAnArchitectStopsTheSelectedDispatchTaskBeforeLaunch (map line 102).
Apart from the 55 roots, the 77 `bazel treatment` rows name 23 current successor cases and two comparison roots: TestAControllersTodo… (map line 8) and TestARootsResumeStarts… (map line 32).
The comparison roots TestAControllersTodo… and TestALostBacklogMove… have `none` rows (map lines 91 and 93).
Each of the 189 `none treatment` rows (map lines 83–271) cites a source line that holds the cited function, `t.Run` name or case name, with one weak citation (map line 91, see Discrepancies).
Each of the 218 current cases that those rows name exists at the head: the top-level function is present, and each subtest name appears as a literal in its package.

#### Discrepancies

1. TestAPersonsStopOfTheParentHoldsAChildItsArchitectParkedUntilTheChildsOwnTodo (root 14) checks something different at the head than at `a7537aa6`. A `none` row now records why: Dispatch refuses the architect's rerun, so the child stays in backlog from the owner's park, and a person's Backlog of it moves nothing; the only move out of backlog is the child's own todo (child_architect_backlog_test.go:109-118, :139-146, :153).
   At `a7537aa6` (child_architect_backlog_test.go:115) it checks that the architect's rerun leaves the child held with nothing launched, and that a person's Backlog of the child keeps the child held by the root's stop.
   At the head (child_architect_backlog_test.go:96) the rerun is refused by Dispatch, the root's resume is the step that must launch nothing, and the step with the person's Backlog of the child is gone.
   The head assertions equal those at `ba5f4cfa1bd2:child_architect_backlog_test.go:101`, so map line 17 matches the archived run but not `a7537aa6`.
2. TestARetryQueuedBeforeAStopTakesNoWorkAfterTheResume (root 23) accepts one more end of the start, and this is the current correct result: when a start reaches the outbox at or below its claim's recorded stop, the outbox ends it without a launch and returns `endsStopped` (packages/daemon/internal/daemon/outbox.go:4308-4320); for an architect that is the `finishedWith{stopped}` error at outbox.go:1643-1647, and the row runner finishes the row on that error and keeps the stop (outbox.go:579-581, :669-674). So at issue_stop_old_start_test.go:153 `stopEnded(err)` is the start's finished end. Main's version of the test accepts it too, and the no-launch check after it is unchanged.
   At issue_stop_old_start_test.go:153 the head accepts an error from the start just below the fence when `stopEnded(err)` is true (`native_stop_lift_test.go:231`: the run ended because a stop of its claim ended it).
   At `a7537aa6:issue_stop_old_start_test.go:57` and at `ba5f4cfa1bd2` the same check requires a nil error ("want it finished").
3. TestALaunchBeforeTheFirstSweepWritesABreakingRoundsReasonsAgain (root 12) has a new assertion text with no `none` row.
   The head form (podupdate_drift_kinds_test.go:671) implies the original, so the verdict is `same (strengthened)`; the entry lists it for the reader to confirm.
4. TestARepositoryCorrectionSettlesItsRecordedTargetAfterRestart had a `none` row ("replaced") although its assertions did not change. The map now keeps only its `bazel treatment` row.
   The only change between podupdate_repository_test.go:621 at `a7537aa6` and :605 at the head is the wait helper `awaitAsked` becoming `awaitInRound`.
5. The `none` row of the comparison root TestAControllersTodo… cited `ba5f4cfa1bd2:issue_reconcile_test.go:724`, which holds `toTodo := func…`; it now cites lines 726-729.
   The stored-asker replay that the product gap is about is at lines 726–729, with `recordOwnWriteIn` at line 727.
6. Three current cases that the notes cite are not named in any `none` row: TestAChildArchitectsRepeatedFailureReachesItsImmediateParent (architect_failing_notice_test.go:27; bazel line 79), TestTheReparentSeedTellsTheNewParentTreeRootOnce (reparent_seed_test.go:42; bazel line 81) and TestTheRetiredTaskParkGateAndPodReleaseRoutesRecordNothing (`packages/daemon/internal/api/retired_routes_test.go:18`; bazel line 67).
   Each has its own `bazel treatment` row, so this is a gap in the successor lists only.
   TestAChildArchitectsRepeatedFailureGoesToItsParentNotPastAFailedParent (architect_failing_notice_test.go:162; bazel line 80) has a `bazel treatment` row but is named by neither a `none` row nor the notes.
7. For 10 roots the archived bodies at `ba5f4cfa1bd2` differ from `a7537aa6`: roots 2, 3, 4, 8, 14, 23, 30, 32, 37 and 51.
   The archived Bazel rows measure the archived bodies, not the `a7537aa6` bodies.

### Per-root comparison

Each entry gives the original file:line at `a7537aa6` (with `ba5f4cfa1bd2` where it differs), what the original asserted, the current case at the head, what the current case keeps, and the verdict.
"Body identical" means that the test body at the head is the same text as at `a7537aa6`.

**1. TestABootBuildsMachinesForLiveClaimsOnly — same**
- Original: boot_live_claims_test.go:15.
  Checks that the done root's claim is queued and over (premise), that the boot supervises exactly the live claims and no over claim, and that the boot reads live claims in one statement.
- Current: same name, boot_live_claims_test.go:15; body identical.

**2. TestAChildsArchitectFirstStartWaitsForItsTreeToRunAgain — changed**
- Original: child_architect_linger_wait_test.go:24 (`ba5f4cfa1bd2`:37); subtests "a reopen inside the linger", "a linger that has run out" and "a re-admitted root waiting for its slot".
  Checks that the parked root lingers, that the child gets no architect claim while its tree lingers, and that the outbox tries the start after the linger runs out.
  Checks that the park gives back every slot, that the re-admitted root waits at admitted/todo under a full cap, and that the child gets no claim and no launch while the root waits for a slot.
  Checks that the root is promoted to in_progress when a slot frees, and that the waiting start acts with one spawn of a fresh claim.
- Current: same name and subtests, child_architect_linger_wait_test.go:25, on the task-native rig.
  The park becomes a person's stop of the root, and the child needs its own Todo before it runs.
  Kept: the outbox tries the start after the linger, the root waits at admitted/todo under a full cap, the stopped tree holds no slot, no launch while the child waits for a slot, the root reaches admitted/in_progress when a slot frees, one start of the child's run, and one spawn of a fresh claim.
  Replaced: "no claim while the tree lingers" becomes "no claim and the first start waiting" (`wantFirstStartHeldByLinger`, :242).
  Added: the root's reopen launches nothing while the root's stop holds the child (:256), and the child's Todo ends the root's stop (:273).
  Dropped: "the parked root lingers".
- Reason: notes line 16, Requirements 31 and 42 at version 203.
  Approved successors (map lines 83–86): b-w-backlog-stop, spec version 203; b-w-close-tree, spec version 203 (root row) or b-w-engine-issue-slots, spec version 203 (subtest rows); b-w-engine-admission-grant, spec version 203.

**3. TestAChildsArchitectsSessionEndsAtTheOwnersBacklogAndItsRerunResumesIt — same (changed against the archived body)**
- Original: child_architect_backlog_test.go:43 (`ba5f4cfa1bd2`:30).
  Checks the architect ready on its session before the Backlog, the child done and out of the workflow after the owner's Backlog, and the architect queued with its session kept after one release and no stop.
  Checks that the rerun child is admitted and in_progress at a later generation, that the same claim is resumed once on its session file, that a duplicate delivery gives one launch in total, and that the resumed launch's catch-up is published last.
  The archived body wants the rerun child at "planning" instead of admitted/in_progress.
- Current: same name, child_architect_backlog_test.go:23, on the task-native rig; every `a7537aa6` assertion is present.
  The setup reads revisions from the board, and the Backlog event carries the status change and the managing parent's park.
- Approved successors (map line 87): b-w-child-status, spec version 203; b-w-engine-admission-grant, spec version 203.
  Notes line 16 covers the move from planning to admitted/in_progress.

**4. TestAChildsStartTellsTheArchitectAboveItOnce — replaced**
- Original: child_architect_doors_test.go:325 (`ba5f4cfa1bd2`:968); subtests "the parent's architect works" and "the parent's architect failed".
  The map cites `117228044df8^:child_architect_doors_test.go:1173` (subtests at :1181 and :1182).
  Checks that the architect above the child (the parent if it works, the root if the parent failed) gets exactly one child-status notice of the child's start and one awaiting-children notice.
  Checks that the child's own architect gets no notice of its own start.
- Current: TestAChildsStartTellsNoArchitectAboveIt, child_architect_doors_test.go:1172, same two subtests.
  Checks the admitted child under its parent, one spawn, the initial catch-up, no child-status and no awaiting-children notice to the parent or the root, and no own-start notice.
  TestAChildArchitectsRepeatedFailureReachesItsImmediateParent (architect_failing_notice_test.go:27) keeps the actionable failure notice to the immediate parent.
  The original "exactly one notice" becomes "no notice"; only the no-own-start check is kept as it was.
- Approved successor (map lines 88–90): b-r-no-act, spec version 13.
  Notes line 40: Infrastructure issue 8378, Requirement 2 at version 13, Requirement 62 at version 203; faults 12 and 32.

**5. TestADaemonRestartMakesNoGitHubCallsBeyondItsCount — same**
- Original: restart_github_calls_test.go:97.
  Checks that the second boot makes only the one read of the default branch.
- Current: same name, :103; body identical.

**6. TestADroppedFirstTaskIsAnsweredToItsPluginAndPromptedOnce — same**
- Original: claim_task_test.go:55.
  Checks one prompt and one armed wait, the planner ready, pending and unconfirmed after the wait runs out, and `claims/task` answering 200 with the prompt's text and delivery.
  Checks no second prompt, a carried word answered 200 with no task, a positional completion refused with 409 HANDOFF_NO_RUN that records nothing, and the task retired at the turn's end.
- Current: same name, :55; body identical.

**7. TestAFailAfterAVerifiedCloseReachesOnlyTheParentArchitectThatOwnsItsRemedy — same**
- Original: closed_check_failed_delivery_test.go:258.
  Checks one outbox notice row for the child with the expected payload, one publish to the architect of the parent that owns the remedy, and no outbox row for the fail of a closed root.
- Current: same name, :259; body identical.

**8. TestAFailedSubArchitectIsRetriedWithFreshBudgetsAtTheChildsNextPhaseStart — replaced**
- Original: child_architect_revive_test.go:23 (`ba5f4cfa1bd2`:30).
  The map cites `d2b1b29f9a62^:child_architect_revive_test.go:30`, whose body equals the archived body; `a7537aa6` adds a first-phase start before the first check.
  Checks that after its relaunches run out the architect is failed with its launch failures counted and its session kept, and that the worker-died and later notices go to the architect above the child.
  Checks that no start is queued before the child's next phase start, that the planner's completion moves the child to implementing and queues one start, and that the same claim is resumed on its session file with fresh budgets and no failure.
- Current: three cases.
  TestAChildsArchitectWhoseLaunchesSpendTheHoursBudgetIsResumedOnItsSessionWhenTheFailureHourEnds (child_architect_revive_test.go:31; subtests "the failure hour ends", "a second fault inside the next hour", "control: the hold's timer never fires") checks that the architect stays launching with its launch held and session kept, one resume on that session when the hour ends, and a second fault capped at the new hour's budget.
  TestAChildArchitectsRepeatedFailureReachesItsCurrentParentAlone (architect_failing_notice_test.go:77) checks that the failure notice goes once to the current parent and not to the earlier one.
  TestAChildArchitectResumesAtItsOriginalFailureHourAfterRestartAndReparent (child_architect_revive_test.go:102) checks that the hold keeps its original deadline across a restart and a re-parent, that the notice goes to the new immediate parent, and one timer resume on the original session.
  The relaunch trigger moves from the child's next phase start to the end of the failure hour, and "failed" becomes a held launch.
- Approved successors (map line 92): b-w-controller, b-w-engine-session-machine and b-w-engine-exhausted-outage, all spec version 203.
  Notes line 44: Requirements 42, 49 and 62 at version 203; faults 13, 27, 28 and 41.

**9. TestAHeldChildOfALingeringTreeReentersOnItsOwnLaterTodo — same (not archived)**
- Original: arm1_lingering_root_todo_test.go:15.
  Checks that the child is held by the root before a listing, its tree, generation, stop and re-admission after a listing over its Todo and notice, and its re-admission after the person's later Todo and the admission read it owes.
- Current: same name, :15; body identical.

**10. TestAKeyedAgentsLookTaskEndsOnItsClaimWhenItsIssueRunsAgain — same**
- Original: workflow_claim_writers_test.go:21.
  Checks that the child's re-entry queues one `retire_look` outbox row aimed at the worker's claim.
- Current: same name, :21; the setup re-reads the child after each write; assertions unchanged.

**11. TestALabelOnlyListingLeavesAHeldChildOfALingeringTreeAsItStood — same**
- Original: native_listing_held_proof_test.go:179.
  Checks that a label-only listing leaves the held child's tree, generation and stop as they stood, that the issue worker settles the earlier notice under the same hold, and the child's re-entry on the person's Todo.
- Current: same name, :184; body identical.

**12. TestALaunchBeforeTheFirstSweepWritesABreakingRoundsReasonsAgain — same (strengthened)**
- Original: podupdate_drift_kinds_test.go:637; subtests "breaking drift restored at boot" and "control: the controller's nonbreaking round".
  Checks one pod replacement at launch, and the round's reasons written again with the breaking marker.
  In the control it checks that the controller's round reasons are not marked as breaking (`runtime.Breaks` false).
- Current: same name and subtests, :643.
  In the control it settles the outbox and then requires the round to equal `podUpdateRound` and the reasons to equal `requestedPodUpdateReasons` ("the project's controller asked for the replacement of this pod", `podupdate_request.go:17`).
  That text does not start with the breaking-drift prefix, so the new check implies the original.
  No `none` row or note records the new text.

**13. TestAPauseWithNoIdleReleaseResumesTheWorkflowsWorkAndNoBackloggedIssue — changed**
- Original: pause_no_release_test.go:15.
  Checks that the pause stops each idle role to queued with its session kept, that nothing is sent while the pause stands, and that the resume releases the held hook prompt.
  Checks that the backlogged issue's worker is not launched and stays queued with its session ended.
- Current: same name, :17.
  Kept: nothing sent while paused, the resume releases the hook's row, and the backlogged worker is not launched and stays queued with its session ended.
  Changed: the pause leaves both original processes alive (same claim and probe); a person's Backlog move is what stops the backlogged worker; the resume sends the held hook once with no new start while the original worker stays alive.
  Dropped: "queued with its session kept after the pause's stop".
  TestProjectPauseStartsNothingAndKeepsBacklogStoppedOnResume (pause_end_session_test.go:113, subtests "operator" and "controller") is named beside it.
- Reason: notes line 18, Requirements 20, 36 and 39 at version 203.
  Approved successors (map line 94): b-w-backlog-stop, spec version 203; b-v-stop-resume, verification version 165.

**14. TestAPersonsStopOfTheParentHoldsAChildItsArchitectParkedUntilTheChildsOwnTodo — changed (same as the archived body)**
- Original: child_architect_backlog_test.go:115 (`ba5f4cfa1bd2`:101).
  At `a7537aa6` it checks the premise that the parked child is at done in Backlog with no stop, and that after a person's Backlog of the root the child is held by the root's stop.
  It then checks that the architect's rerun leaves the child held with nothing launched, that a person's Backlog of the child keeps it held by the root, and that the child's own Todo brings it back at a later generation with no stop.
- Current: same name, child_architect_backlog_test.go:96; its assertions equal the archived ones.
  `wantTheChildsHoldAtTheNotice` (issue_stop_old_start_test.go:184) checks that the hold sits at the revision of the notice of the root's stop.
  The root's resume must leave the child held with nothing launched, and Dispatch must refuse the architect's rerun of the child.
  The child's own Todo frees it as before.
  Dropped against `a7537aa6`: the daemon-side rerun check and the step with the person's Backlog of the child.
- No `none` row and no note; see Discrepancies item 1.

**15. TestAQueuedPauseWaveIsPacedOnlyAtAConfiguredRate — same**
- Original: pause_checks_test.go:225.
  Checks that the resume releases every held row, that the pacer launches the configured number and holds the rest before the clock moves, that each launch is at the resume's instant and each wake waits for a launch turn, and that no claim appears twice.
- Current: same name, :277.
  The pause's stops now come from `runLegacyPauseStop` (pause_rig_test.go:744), a stop row written as an earlier daemon wrote it, and the test waits for the held rows; assertions unchanged.

**16. TestAReadmissionWhileTheReviewersOwedStartIsUndeliveredReadsTheChildsTasksAndQueuesNoStart — same (not archived)**
- Original: readmission_owed_start_test.go:16; the migration renamed it from …StartsTheReviewerAgain.
  Checks that the tester's pass moves the child to reviewing with a reviewer start queued, and that after close and Todo the re-admission asks one read of the child's tasks, leaves no reviewer start and records nothing taken.
- Current: same name, :21; body identical.

**17. TestAReadmittedRootsCatchUpReadsFromItsReadmission — same**
- Original: awaiting_catchup_test.go:1461.
  Checks the reopened root at generation 2 and admitted, the catch-up cursor at 0, no changes request of the old generation told, and one event-log read after the re-admission's handout.
- Current: same name, :1465; body identical.

**18. TestARecordedChildsStatusOnlyTodoStillOwesItsPass — same**
- Original: first_child_adoption_test.go:98.
  Checks that a status-only Todo leaves the parent unchanged with no reread, re-enters the child at Todo under the same parent, and owes one pass without reading the project.
- Current: same name, :98; body identical.

**19. TestAReplacedPhaseWorkerGetsItsUnfinishedTaskOnceWhenItsNewProcessIsReady — changed**
- Original: podupdate_ready_task_test.go:232.
  Checks that the update answer records no completed work, that after the round's replacement launch 2 has one new process and launch 1 is retired, that the brief names a report identity, and that the new process gets the task once under the new binding and nothing more after another pass.
- Current: same name, :233; all those checks are kept.
  The round's replacement of the pod is removed; the pod is now lost instead.
  Added: no pod replacement at one minute, at the grace period or at 24 hours while the task is unfinished, a hold line naming the unfinished task, nothing delivered to the replacement before it is ready, and launch 2 of the unchanged task with the same brief.
- Approved successors (map line 95): b-w-engine-authorities, spec version 203; b-v-image-drift, verification version 165; fault 6.

**20. TestARepositoryCorrectionSettlesItsRecordedTargetAfterRestart — same**
- Original: podupdate_repository_test.go:621.
  Checks one pending replacement, no replacement calls and no pending records after the restart, no report of an unexpected pod loss, and a replay that names the original repository, pod and round.
- Current: same name, :605; the only change is the wait helper `awaitAsked` becoming `awaitInRound`.
- Map line 96 is a `none` row with approved successors b-w-engine-authorities, spec version 203, and b-v-image-drift, verification version 165, although no assertion changed; see Discrepancies item 4.

**21. TestARetainedEventKeepsTheSessionFenceOfItsActor — same**
- Original: retained_event_test.go:91.
  Checks the session's committed title edit and Dispatch's record of it, the refused park, the person's persisted park, the retained edit decoded with its session actor, the root still running with its slot, and no Dispatch read for a recorded issue.
- Current: same name, :91; the position read now passes `intake.NoBarrier()`; assertions unchanged.

**22. TestARetiredClaimIsRetriedAfterARestart — same**
- Original: claims_boot_reads_test.go:140.
  Checks the stop answer, the stopped reviewer queued on its session and over once its issue is done, no restore of the over claim at boot, one live-claim read statement, and the retried reviewer back on its recorded session.
- Current: same name, :140; body identical.

**23. TestARetryQueuedBeforeAStopTakesNoWorkAfterTheResume — changed (relaxed)**
- Original: issue_stop_old_start_test.go:57; subtests "the stop's fence kept" and "control: the stop's fence removed".
  Checks the premise that the architect is queued with its session kept after the stop, and that the start held from before the stop finishes without acting, launches nothing and leaves the architect queued.
  Checks that the claim's fence is the stop's release row, and that a start just below the fence finishes with no error and launches only when the fence is removed.
  The archived body differs only in the sequence of the release event (2 at `a7537aa6`, 5 at `ba5f4cfa1bd2`).
- Current: same name and subtests, :92.
  At :153 the start just below the fence may now also end with an error for which `stopEnded` is true; every other check is kept.
  The current outbox ends a fenced architect start with that error (`endsStopped`, outbox.go:1643-1647), and main's version of the test accepts it too; the launch check after it is unchanged.
- No `none` row and no note; see Discrepancies item 2.

**24. TestAReviewerReceivesItsTaskAndMessageWhilePodReplacementIsPaced — same (not archived)**
- Original: reviewer_pod_test.go:45.
  Checks the reviewer's task sent once with the review contract, the held message delivered once to the reviewer's topic, no round and the original pod, and no pod replacement.
- Current: same name, :45; body identical.

**25. TestARoleMessageThePauseHeldForARoleItStoppedIsDeliveredOnceAfterTheResume — same**
- Original: pause_held_role_message_test.go:21.
  Checks no publish while paused, the row kept while paused, the row not ended at its first attempt, and one delivery after the resume.
- Current: same name, :70; all checks kept.
  The pause's stop now comes from `runLegacyPauseStop`, and `passRowWait` (:443) moves the clock past the row's back-off.
- Approved successors (map line 97): b-w-backlog-stop and b-w-deliver-ready, spec version 203; TestPauseHoldsEveryStart (pause_checks_test.go:38) is named beside it.

**26. TestARoleMessageThePauseHeldForARoleItStoppedSurvivesASecondPauseBeforeTheRoleIsBack — same**
- Original: pause_held_role_message_test.go:126.
  Checks the row not ended after the first resume, the implementer with no process after the second pause, one due row, the row marked with the second pause, a paced wake line, and one delivery with its body.
- Current: same name, :178; the same setup change as root 25; all checks kept.
- Approved successors (map line 98): as root 25.

**27. TestARoleMessageThePauseHeldForARoleItStoppedSurvivesASecondPauseWhoseStopItsResumeCancels — changed**
- Original: pause_held_role_message_test.go:198.
  Checks the row not ended after the first resume, one due row, the implementer's launch still shown while the end's runtime call runs, one open stop cancelled by the second resume, the row still owed under the first pause's stop, and one delivery.
- Current: same name, :251.
  Dropped: "the launch still shown while the end's runtime call runs", with its pacing step.
  Added: the earlier daemon left one pending stop under the second pause, the second pause does not change the original launching worker, and the cancelled stop changes nothing (generation, locator, launches, suspends).
  The other checks are kept.
  The archived run failed this test.
- Reason: notes line 18.
  Approved successors (map line 99): b-w-backlog-stop and b-w-deliver-ready, spec version 203; b-v-deliver-event, verification version 165; TestAPauseStopTheResumeOvertakesStopsNothing (pause_stop_test.go:493) is named beside it.

**28. TestARoleMessageThePauseHeldForARoleItStoppedSurvivesTheGapBetweenItsReadyAndItsRoleClaim — same**
- Original: pause_held_role_message_test.go:89.
  Checks one delivery with its body when the row runs between the role's ready and its role claim.
- Current: same name, :139; the same setup change as root 25; the check is kept.
- Approved successors (map line 100): as root 25.

**29. TestAStaleIssueTheCatchUpMadeLevelIsNotOwedAgain — same**
- Original: issue_reconcile_test.go:1008.
  Checks that the pass reads the catch-up's log, that the issue stands at the delivered Backlog, and that nothing is owed or left out.
- Current: same name, :1182; body identical.

**30. TestAStartQueuedBeforeAStopTakesNoWorkAfterTheResume — same (extended)**
- Original: issue_stop_old_start_test.go:17; the archived body differs only in the release sequence (2 against 5).
  Checks that the release queues one first start, that the start held from before the stop finishes without acting and launches nothing after the resume, that its row is drained, and that the child re-enters at generation 2 on its own Todo.
- Current: same name, :17; all checks kept.
  Added: the held start run after the root's resume and before the child's Todo launches nothing while the root's stop holds the child, and the child is re-admitted on the person's own committed Todo (issue_stop_old_start_test.go:34-42 and :62-65).
  This rig grants the re-admitted child no admission slot, so the fresh launch after a child's own Todo is observed in root 54 instead (one start naming the re-admission, one spawn).
  Map line 101 names it as a successor of root 54.

**31. TestAnArchitectStopsTheSelectedDispatchTaskBeforeLaunch — retired**
- Original: stop_before_first_step_test.go:14; the map cites `9f424bc99578^:stop_before_first_step_test.go:14`, whose body equals `a7537aa6`.
  Calls POST /legion/v1/tasks/stop.
  Checks 404 TASK_NOT_FOUND with no change for an absent task, 200 for the selected task with the plan unchanged and exactly the unstarted task muted, and 200 with no custody change for a repeat.
- Current: TestTheFormerStopLeavesTheSelectedDispatchTaskUnchangedBeforeLaunch, stop_before_first_step_test.go:29; subtests "unknown task", "selected task", "replay of the selected task", "a Dispatch Backlog move holds the selected task before launch" and "a Dispatch Todo move releases the selected task for its first launch".
  Each request to the former route gets 410 ROUTE_REMOVED and changes no Dispatch workflow, launch custody, architect claim, local stop or generation.
  The Backlog and Todo subtests check the supported way to hold and release the task.
  TASK_NOT_FOUND and the muting of the unstarted task have no successor, because the route is removed.
- Approved successors (map line 102): b-v-retire-task-stop, verification version 165; b-w-backlog-stop, spec version 203.
  Notes line 50; faults 14 and 29–31.

**32. TestAnOlderPriorityEventDeliveredAgainLeavesTheNewerPriority — same (strengthened)**
- Original: gateway_class_booted_test.go:455 (`ba5f4cfa1bd2`:430).
  Waits up to the settle bound for the priority to leave P2, ignores the result, and then requires own and resolved priority P2.
- Current: same name, :433; the same form as the archived body.
  Fails if own or resolved priority is not P2 at any poll during the settle bound.

**33. TestAnUpdateAnswerBeforeTheTurnFrameKeepsTheTaskOwed — same**
- Original: podupdate_ready_task_test.go:327.
  Checks the initial prompted and unconfirmed task, the assignment at an earlier work revision after the early answer, no recorded completion, and the stored claim unchanged.
- Current: same name, :361; body identical.

**34. TestAnUpdateAnswerRemainsUnfinishedAfterTheRoundEnds — same**
- Original: podupdate_ready_task_test.go:301.
  Checks the assignment at an earlier work revision after the answer, and no completion after the round ends.
- Current: same name, :335; body identical.

**35. TestClearedGenerationPublishesTheEmptySetPerIssue — same**
- Original: design_gates_publish_test.go:510.
  Checks the adoption and re-admission premises, and that each issue's gate rows are kept after a child and a sibling re-enter.
- Current: same name, :498; body identical.

**36. TestEachReaderOfWhoApprovedTakesOnlyAPersonsApprovalOrItsCarry — changed**
- Original: who_approved_readers_test.go:125.
  Runs nine reader sites for each of 11 approval makers and checks each site's result (a person's approval or its carry taken, any other approval refused) and its "not a person's approval" log lines.
  The sites are the live approval of a gated root's spec, the gate seed's read, a person's handover of a parked labelled root, the pending-basis seed's read of the ancestor's approval, the re-parent seed's read of the new parent's approval, the pending-basis seed's reviews read of a person's carry, its check that the newest review is the read's carry, and the design news's baseline.
  The ninth site is the wrapper "register_gate's reads" (line 304), which calls `registerGateRows`.
- Current: same name, :158.
  Keeps seven sites with all 11 makers and the same checks; the reviews request moves from /api/v1 to /api/v2.
  The re-parent seed site and the registration wrapper move to successor cases, compared in the next two sections.
- Approved successors (map line 103): b-w-approval-transition, spec version 203; b-v-approval-basis, verification version 165.

**37. TestEveryDoorStartsTheChildsArchitect — same (extended; changed against the archived body)**
- Original: child_architect_doors_test.go:277 (`ba5f4cfa1bd2`:913); the map lists the subtest "a blocker's close".
  Checks that the held child's entry queues no architect start and makes no claim until its first phase starts, that it stands admitted while its blocker works, and that it is admitted and in_progress once the blocker is done.
  The archived body wants "planning" once the blocker is done.
- Current: same name, :1064, on the task-native rig; the person's moves carry the person and the status change.
  Checks no start and no claim while the blocker is open, admitted/todo while the blocker works, and admitted/in_progress once it is done.
- Approved successors (map lines 266–267): b-w-controller, spec version 203; b-w-engine-admission-grant, spec version 203.

**38. TestFirstTaskLaunchRespectsTheClaimStop — same**
- Original: task_launch_readmission_test.go:85.
  Checks a stopped claim with a mark and no process, no launch row before the first launch, no change from a pre-stop attempt, one start with the mark cleared after the person's Todo, and the first launch bound to its generation.
- Current: same name, :90; body identical.

**39. TestGateChangeQueuesItsDispatchPublication — same**
- Original: design_gates_publish_test.go:393.
  Checks the gate rows after a version event, a person's approval and a hand-over, and the gates carried to the new root.
- Current: same name, :381; body identical.

**40. TestNativeCloseRecoveryUsesPriorAdmissionAndCurrentMembership — same**
- Original: native_close_membership_test.go:25.
  Checks the handout revision, the missed-stop reads, the stop release after the title edit, no release by a masked parent change, no advance for a stale root, and the admitted root's recovered close, result and Todo.
- Current: same name, :26; the events path moves from /api/v1 to /api/v2 and the page and queue callbacks change shape; assertions unchanged.

**41. TestNativeReconcileStartsUnrelatedWorkWhileProductionIsPending — same (not archived)**
- Original: task_production_unrelated_start_test.go:16.
  Checks that unrelated work is taken and launched under the right authority and started while production is pending, and that no work starts before its last input is ready.
- Current: same name, :17; the setup adds a record store and removes the production check role from the plan while the production attempt stays pending; assertions unchanged.

**42. TestPauseHoldsAcrossRestart — changed**
- Original: pause_checks_test.go:566.
  Checks that G's turn is still running once the pause asks its stop, that the restart relaunches each role stored queued or with its process, that G is idle holding its outbox row until its result, paced wake lines after the resume, and launches and held rows read by k3.
- Current: same name, :620.
  Added: a fresh pause writes no stop rows; the stops of S, T and R come from `runLegacyPauseStop`.
  Dropped: "G is still running once the pause asked its stop".
  Changed: H's listener wake becomes a held role message; H keeps its original process through the restart and the resume, and the message is published once after the resume.
  S, T and R are relaunched once each with paced wake lines, as before.
- Reason: notes line 18; fault 38.
  Approved successors (map line 268): b-w-in-flight, b-w-backlog-stop and b-w-deliver-ready, all spec version 203; TestPauseHoldsEveryStart (pause_checks_test.go:38) is named beside it.

**43. TestPlanVersionCanDeleteOnlyReader — same**
- Original: tasks_unattested_test.go:39.
  Checks plan version 1 registered with 200, no attempt for the reader of work in progress, and version 2 keeping the running implementer without advancing its dependent.
- Current: same name, :103; body identical.

**44. TestProjectReleaseSettlesTheRecordOfALaunchRefusedAfterRoundPodEnds — same**
- Original: project_release_settle_test.go:136.
  Checks the launch's reading of the round, the launch's record in the store, and no replacement kept in memory.
- Current: same name, :154; body identical.

**45. TestProjectReleaseSettlesTheRecordOfARoundCallThatRanOut — same**
- Original: project_release_settle_test.go:153.
  Checks one replacement by issue and the round's record in the store.
- Current: same name, :171; body identical.

**46. TestProjectReleaseWaitsForAPodUpdateSweepInFlight — changed**
- Original: project_release_settle_test.go:260.
  Checks that the release waits for a sweep pass in flight, that the release is recorded, that the pod's line is `deleted_lost` by what its launcher read, that the round's replacement is asked before the delete, and that no replacement record or notice remains.
- Current: same name, :278; the workspace script is removed.
  The pod's line must now be deleted with no count and no reason, because the release reads no workspace; the other checks are kept.
  TestProjectReleaseDeletesEligiblePodsWithoutWorkspaceInspection (project_release_test.go:166) is named beside it.
- Reason: notes line 20.
  Approved successors (map line 269): b-w-engine-authorities, spec version 203; b-v-image-drift, verification version 165.

**47. TestTheBootAppliesAPersonsAnswerThatWaitedInDispatch — same**
- Original: boot_missed_answer_test.go:20.
  Checks that the person's answer is applied within a minute of the boot with no event, and that the catch-up's processed event is recorded.
- Current: same name, :20; body identical.

**48. TestTheBootGivesNoSlotToARootItCatchesUpBeforeItsCatchUpEnds — same**
- Original: boot_catch_up_hold_test.go:22.
  Checks no slot, reservation or task plan for the root before its catch-up ends, and the catch-up's completion recorded.
- Current: same name, :22; body identical.

**49. TestTheDaemonStopsItsTaskConfirmationBeforeClosingItsStore — same**
- Original: tasks_attestation_test.go:266.
  Checks that the daemon cancels its held task confirmation when it stops, within the drain deadline and before the store's shutdown stamp, and that the cancelled confirmation reports no result.
- Current: same name, :845; body identical.

**50. TestTheGatewayClassFollowsALivePriorityChangeOfARunningRoot — same**
- Original: gateway_class_booted_test.go:442 (`ba5f4cfa1bd2`:417).
  Its checks are in the rig helpers: the resolved priority reaches P0 and the pinned writes arrive.
- Current: same name, :420; body identical.

**51. TestTheGatewayClassFollowsEachPriorityChangeBooted — same**
- Original: gateway_class_booted_test.go:488 (`ba5f4cfa1bd2`:463).
  Checks one boot, the boot id told once, one scan of the marks, no write for a first P1 record or a `priority_from`-only event, a second boot after the restart, and the restart's writes within two minutes with P0 in the state.
- Current: same name, :466; the only change is reading the state through the daemon (`r.d.state()`).

**52. TestTheGenerationBoundsUpgradeLetsTheSettleEndAStaleRun — changed**
- Original: generation_bounds_upgrade_test.go:22.
  Checks the seed at generation 2, the migrations applied, the backfilled run open at generation 1 after the boot, the move back taken, and the settle ending the run.
- Current: same name, :22.
  Kept: the seed at generation 2, the migrations, and the backfilled run open after the boot.
  Added: one native import staged, the positional move back refused with TASK_WORKFLOW_OWNED_BY_DISPATCH, no runs or starts written, the run still open, and the issue still at retro.
  Dropped: "the move back taken" and "the settle ends the run".
  TestGroupedTaskReturnSurvivesReplacingThePreviousDaemon (task_grouped_return_outage_test.go:151) is named beside it.
- Reason: notes line 20.
  Approved successors (map line 270): b-w-workflow-transition and b-w-engine-mode-fence, spec version 203; b-v-workflow-upgrade, verification version 165.

**53. TestTheResumeLetsAnArchitectOnlyPodsOpenRoundReleaseItsCleanDisk — same**
- Original: pause_checks_test.go:775.
  Checks that the paused architect's pod is not replaced and its round stays open, that after the resume the architect is not launched and its pod is replaced once, and that the round makes no read of the architect's disk.
- Current: same name, :873; all checks kept.
  The setup holds pod replacement until the pause lands and takes the stop from `runLegacyPauseStop`.
- Approved successors (map line 271): b-w-backlog-stop and b-w-engine-authorities, spec version 203; b-v-image-drift, verification version 165.

**54. TestAWaitingChildArchitectStartRunsAfterReadmissionWithoutARefRequest (supplement) — changed**
- Original: child_architect_branch_order_test.go:11 (`ba5f4cfa1bd2`:25, same body).
  Checks that the outbox tried the child's architect start while the tree was parked, that after re-admission the one waiting start keeps its row, and that GitHub saw no ref creation and no ref read.
- Current: same name, :12.
  The tree is stopped instead of parked; nothing launches while the root's stop holds the child; the root reopens and the child gets its own Todo.
  Checks the re-admission committed on that Todo, no launch before the outbox runs, the start naming the re-admission (:71), the waiting start acting, and Dispatch holding the admission written after the Todo.
  The two GitHub checks are kept; "the one start that waited" becomes "the start names the re-admission".
  The archived run failed this test.
- Approved successors (map line 101): b-w-backlog-stop and b-w-engine-run-epoch, spec version 203; TestAStartQueuedBeforeAStopTakesNoWorkAfterTheResume is named beside it.

**55. TestTaskAdmissionGrantWakesCurrentIssueAfterCommit (supplement) — same (extended)**
- Original: task_admission_cutover_test.go:77 (same body at `ba5f4cfa1bd2`).
  Checks no slot before the issue is eligible, the grant waking the issue after its slot commits, and no slot for an unlabelled issue.
- Current: same name, :78; all checks kept.
  Added: the slots name only the issue, the issue is read before its slot commits and again first after the commit, and the boot holds the issue's supervise outbox rows.
  The archived run failed this test; fault 1.

### Registration route, by group

#### What the original asserted

The original source is `22bcff31c371^:who_approved_register_test.go`, function `registerGateRows` at line 91 (line 90 at `a7537aa6` and `ba5f4cfa1bd2`).
It runs under the wrapper "register_gate's reads" at who_approved_readers_test.go:304, with the same line at `a7537aa6` and `ba5f4cfa1bd2`.
Each cell first posts a grant to POST /legion/v1/grants and requires 200.
It then posts the registration to POST /legion/v1/gates/register through `registerGate` (readback_bus_rig_test.go:140), and requires 200 or the cell's refusal code.
It then counts the "not a person's approval" log lines for each Dispatch read (approval, reviews, nearer, ancestor, ancestor_reviews), limited to the cell's documents, and fails if a line does not name the maker.
It does not read the design gate row after a 200, and it does not count Dispatch calls.
The 11 makers are: a person, a person with no kind key, a carry of a person's approval, a carry of a plan review, a plan review, a session, a user with an empty id, an App, an approval naming nobody, system, and the empty kind of a shared token.
The first three are the person makers: they log no line.

| Group (original name) | Cell line | Original answer for each maker | Read that logs a line for a non-person maker | Current cases beside the retired route (map) |
|---|---|---|---|---|
| another issue's document | 155 | ARTIFACT_NOT_ON_ISSUE | approval | TestSelectedTask…/maker; TestFrozenApprovedVersionSelectedTaskBasis |
| a version above Dispatch's latest | 158 | VERSION_NOT_IN_DISPATCH | approval | TestSelectedTask…/maker; TestFrozenApprovedVersionHigherApprovalDoesNotReleaseCitedDraft |
| a standing ancestor approval at another version | 161 | BASIS_VERSION_MISMATCH | ancestor | TestSelectedTask…/maker; TestFrozenApprovedVersionHigherApprovalDoesNotReleaseCitedDraft |
| a stale ancestor approval | 164 | BASIS_NOT_APPROVED | ancestor | TestSelectedTask…/maker; TestFrozenApprovedVersionHigherApprovalDoesNotReleaseCitedDraft |
| a sibling's document | 167 | BASIS_NOT_ON_CHAIN | ancestor | TestSelectedTask…/maker; TestFrozenApprovedVersionSelectedTaskBasis |
| an open request on a version the maker approved | 170 | BASIS_REQUEST_NOT_OPEN | ancestor_reviews | TestSelectedTask…/maker; TestFrozenApprovedVersionRequestedSpecV3UnversionedTask |
| an open request on 5 whose newest review is the maker's approval of 4 | 173 | 200 | ancestor_reviews | TestSelectedTask…/maker; TestFrozenApprovedVersionRequestedSpecV3UnversionedTask |
| an open request on 5 whose reviews are a person's changes request and the maker's approval of 4 | 176 | 200 | ancestor_reviews | TestSelectedTask…/maker; TestFrozenApprovedVersionRequestedSpecV3UnversionedTask |
| the root's own approval read, going on to a basis | 183 | 200 | approval and reviews | TestSelectedTask…/maker |
| the root awaiting, its newest review the maker's approval of an older version | 186 | 200 | reviews | TestSelectedTask…/maker |
| a standing ancestor approval at the named version | 194 | 200 for the person makers; BASIS_NOT_BY_PERSON for the others | ancestor | TestSelectedTask…/maker; TestFrozenApprovedVersionSelectedTaskBasis |
| a nearer ancestor's approval | 198 | BASIS_NOT_NEAREST | nearer | TestSelectedTask…/maker; TestFrozenApprovedVersionSelectedTaskBasis |
| the same session's approval in the approval read and the reviews read (single leaf) | 207 | 200 | approval 1, reviews 1 | none |
| a session's approval in the approval read and an App's newer one in the reviews read (single leaf) | 209 | 200 | approval 1, reviews 1 | none |
| two approvals by the same session of one version, one in each read (single leaf) | 211 | 200 | approval 1, reviews 1 | none |
| an open request whose reviews hold two approvals that are no person's (single leaf) | 272 | 200 | ancestor_reviews 2 | TestFrozenApprovedVersionRequestedSpecV3UnversionedTask |
| an open request whose reviews hold two persons' approvals (single leaf) | 273 | 200 | no line | TestFrozenApprovedVersionRequestedSpecV3UnversionedTask |

Cell lines are in `22bcff31c371^:who_approved_register_test.go`; the group rows of the map cite the scenario-name lines 137–142.
Twelve groups with 11 makers each give 132 leaves; the five single leaves give 137.
"TestSelectedTask…/maker" is TestSelectedTaskTakesOnlyAPersonsDesignApprovalOrItsCarry with the subtest of the same maker.
Every group and leaf row also names TestTheRetiredGateRouteRefusesEveryArchivedRegistration with the same path.
The wrapper row (map line 104) names the retired route's wrapper, TestSelectedTaskTakesOnlyAPersonsDesignApprovalOrItsCarry and TestSelectedTaskWaitsForFirstApprovalOfItsCitedSpecVersion.
Approved successors on each row: b-v-approval-basis, verification version 165; b-w-approval-transition, spec version 203.

#### What the current cases check

- TestTheRetiredGateRouteRefusesEveryArchivedRegistration (retired_gate_fixtures_test.go:36) has the same wrapper, the same 12 groups and the same 137 leaves.
  Group names lose their commas, for example "the root's own approval read going on to a basis".
  It first decodes the archived requirement and verification blocks through the current Dispatch client.
  Each leaf sends the archived request with the original issue, document and basis ids, versions and reason.
  Each leaf checks 410 ROUTE_REMOVED, no Dispatch call, no change in the counts of processed events, outbox rows and design gates, and that the request body was not consumed (fault 39).
  It does not check the "not a person's approval" log lines.
- TestTheRetiredTaskParkGateAndPodReleaseRoutesRecordNothing (`packages/daemon/internal/api/retired_routes_test.go:18`) calls the design-gate route with the plugin's body, with no body and with a body that does not decode.
  It checks the refusal, no fact, outbox row, design gate or Dispatch read or write, and that the serving contract no longer takes the route (faults 8 and 9).
- TestSelectedTaskTakesOnlyAPersonsDesignApprovalOrItsCarry (`packages/envoy/internal/dispatch/api/tests/workflow/workflow_task_spec_approval_test.go:22`) uses the same 11 maker names.
  It checks that a take before any review gets 409, seeds the maker's review of pinned version 2 (a carry seeds version 1 and a version 2 that carries it), and then takes the task.
  The person makers get 200 and a new attempt for the team; the others get 409 "still needs its spec approval" and no stored attempt (faults 15–25).
- TestSelectedTaskWaitsForFirstApprovalOfItsCitedSpecVersion (:89) checks an open approval request for version 2 waiting on a person, an early take refused, one personal approval of version 2 through the request, and the implementer then confirmed (fault 26).
- TestFrozenApprovedVersionSelectedTaskBasis (:127) gives a child its own held spec and cites the child's spec at version 2, at version 3 (a draft), unversioned, and the parent's spec at version 3.
  It checks readiness (approved and unversioned ready, draft and parent citation not ready), 409 for the draft and the parent citation, and no stored attempt.
  After a person approves the child's version 3 the draft is taken; the parent citation stays 409 although the parent's version 3 holds a person's approval; three attempts with one launch each.
- TestFrozenApprovedVersionHigherApprovalDoesNotReleaseCitedDraft (:303) checks that a person's approval of version 3 does not release a task that cites version 2.
- TestFrozenApprovedVersionRequestedSpecV3UnversionedTask (:319) checks that an open request for version 3 holds an unversioned citation while version 2 is the only approval, and releases it once version 3 is approved.
- TestEachReaderOfWhoApprovedTakesOnlyAPersonsApprovalOrItsCarry keeps its seven other reader sites, with their per-maker results and log-line checks.

#### Where the successor checks a different thing

The original asserted a daemon answer to a gate registration (200, which registered the gate, or a refusal code) and which Dispatch reads logged a non-person approval.
The Dispatch successors assert whether Dispatch lets a team take a task (200 with a stored attempt, or 409 with none).
Approval now authorizes a task take in Dispatch; it no longer grants a daemon gate registration.
The retired-route case checks only that the former request is refused and has no effect; it checks no approval decision.
The original could register on a standing ancestor approval (200 for the person makers at the named version); the successor refuses a task that cites an ancestor's spec even when that spec holds a person's approval of the cited version.
No successor case chooses a basis among ancestors.

These original assertions have no successor, because the route is retired:
- the refusal codes ARTIFACT_NOT_ON_ISSUE, VERSION_NOT_IN_DISPATCH, BASIS_VERSION_MISMATCH, BASIS_NOT_APPROVED, BASIS_NOT_ON_CHAIN, BASIS_REQUEST_NOT_OPEN, BASIS_NOT_NEAREST and BASIS_NOT_BY_PERSON;
- the count of "not a person's approval" log lines for each read (approval, reviews, nearer, ancestor, ancestor_reviews) and the check that each line names the maker;
- the three single leaves about one session's approvals across the approval and reviews reads, which only the retired-route case carries.
The nearest analogs are the frozen-version refusals of a foreign citation and of a version that the approval does not cover.

#### Re-parent seed site

- Original: the site "the re-parent seed's read of the new parent's approval" at `22bcff31c371^:who_approved_readers_test.go:190` (map lines 254–265: one group row and 11 maker rows, all citing line 190).
  For the person makers the seed takes "R1's path", a message that contains "with register_gate's basis".
  For the other makers it takes "today's words" and logs the version 7 "not a person's approval" lines.
- Current: TestTheReparentSeedTellsTheRootItStaysItsOwnTreeWithNoDispatchRead (reparent_seed_test.go:32), one subtest for each of the 11 makers.
  Each subtest checks zero Dispatch calls, and one exact own-tree message to the re-parented root and one child-status notice to its tree root, after delivery and again after a replay.
  TestTheReparentSeedTellsTheNewParentTreeRootOnce (:42) separates the immediate parent from its tree root and checks that only the tree root gets the notice.
- Verdict: changed; the outcome no longer depends on the approval maker, and no approval is read.
  Notes line 34 gives the reason and the pull request link; faults 10, 11, 33, 37 and 40.
  Approved successors on each row: b-w-approval-transition, spec version 203; b-v-approval-basis, verification version 165.

### Comparison-only roots (outside the 55)

- TestAControllersTodoOfAStoppedChildTheReconcileReadPastALaterStatusEditResumesItOnce: issue_reconcile_test.go:696 at `a7537aa6` and `ba5f4cfa1bd2`, :886 at the head; bazel line 8; map line 91 records the product gap that notes line 24 describes.
- TestALostBacklogMoveStopsTheIssueWhenTheIntakeGivesUpItsEvent: issue_reconcile_test.go:369 at `a7537aa6`; map line 93 cites `a2f817daed0b^:issue_reconcile_test.go:423`.
  Its successors are TestBacklogStopTheGiveUpsReadTakesTheStatusALostEventSet/a_person's_backlog (task_backlog_stop_test.go:1049) and TestEachWakeReadsWhatItsLossOwes/the_give-up_and_gap (issue_reconcile_test.go:571); approved successors b-v-engine-replay, verification version 165, and b-w-backlog-stop, spec version 203.
- TestARootsResumeStartsNoDescendantAndAChildsOwnTodoResumesIt: `packages/daemon/internal/admit/issue_stop_test.go:501` at `a7537aa6`, :573 at the head, body identical; bazel line 32.

### Historical identity: 617db7a92a6e

This section gives historical identity only.
It gives no verdict, and no verdict above depends on it.

`617db7a92a6e` is a merge whose first parent is `a7537aa6` and whose second parent is `705064b9ef61` (main).
Its message says that the child-architect rig files and issue_stop_old_start_test.go take main's version, because pull request 16737 rewrote the rig.
It also says that the child-architect tests stay failing on purpose until Infrastructure issue 10356 settles the first-phase question.

All 55 roots and the three comparison roots exist at `617db7a92a6e`.
For every one of them the line and the body equal those at `ba5f4cfa1bd2`.
Ten roots there differ from `a7537aa6`: roots 2, 3, 4, 8, 14, 23, 30, 32, 37 and 51.
Two of those, roots 32 and 51, are in gateway_class_booted_test.go, which the commit message does not name.

Tests that carry the comment "This test fails on main and is kept failing on purpose" at `617db7a92a6e`:

| Comment line | Test (line) | In the 55 | Failure the archived body expects |
|---|---|---|---|
| child_architect_backlog_test.go:23 | TestAChildsArchitectsSessionEndsAtTheOwnersBacklogAndItsRerunResumesIt (:30) | root 3 | the rerun child is admitted at generation 2, want planning |
| child_architect_branch_order_test.go:12 | TestAWaitingChildArchitectStartRunsAfterReadmissionWithoutARefRequest (:25) | root 54 | the lingering tree's child got an architect claim |
| child_architect_doors_test.go:906 | TestEveryDoorStartsTheChildsArchitect (:913) | root 37 | the child stands at admitted once its blocker is done, want planning |
| child_architect_doors_test.go:961 | TestAChildsStartTellsTheArchitectAboveItOnce (:968) | root 4 | the architect above was published a child-status notice |
| child_architect_linger_wait_test.go:24 | TestAChildsArchitectFirstStartWaitsForItsTreeToRunAgain (:37) | root 2 | (comment only) |
| child_architect_revive_test.go:22 | TestAFailedSubArchitectIsRetriedWithFreshBudgetsAtTheChildsNextPhaseStart (:30) | root 8 | the supervisor holds no planner claim |
| child_architect_handover_test.go:13 | TestAHandedOverChildKeepsItsArchitectsSession (:20) | no | (comment only) |
| child_architect_linger_test.go:11 | TestAChildsArchitectFirstStartHeldByALingerIsQueuedWhenTheTreeReopens (:18) | no | (comment only) |

## Observations added at the repair head

`TestAWaitingChildArchitectStartRunsAfterReadmissionWithoutARefRequest` checks that the held first start launched nothing while the root's stop held the child.
After the person's Todo it reads the committed re-admission: the person's Todo event in Dispatch, the child's re-admitted generation and sequence, and the daemon's cursor at or past that event.
It checks that nothing launched before the outbox ran, that the one start of the new generation names that re-admission, that the start gives one spawn, that Dispatch holds the daemon's admission written after the Todo, and that GitHub saw no ref request and no ref read.
`TestTaskAdmissionGrantWakesCurrentIssueAfterCommit` records each Dispatch workflow read with its issue, whether the issue's slot had committed and whether the change had been published.
It checks that the one slot names the changed issue, that a read of that issue came before the slot committed, and that the first read after the commit is of the admitted issue.
`TestTheFormerStopLeavesTheSelectedDispatchTaskUnchangedBeforeLaunch` reads the daemon's record of the person's Backlog event (its stop sequence) and of the later Todo event (the re-admitted generation and sequence) before it takes the first launch of the same selected task.
`TestAStartQueuedBeforeAStopTakesNoWorkAfterTheResume` runs the held first start after the root's resume and before the child's own Todo and checks that it launches nothing, then reads the person's Todo from Dispatch and checks the child's re-admission on it.
`TestAReplacedPhaseWorkerGetsItsUnfinishedTaskOnceWhenItsNewProcessIsReady` checks that launch 2 of the replacement carries the issue, task and attempt of launch 1 and the same brief.
`TestPauseHoldsAcrossRestart` needed no change: it holds the pause and its held rows through the restart, reads G's unsettled delivery after its turn ends, and requires one copy of H's message on H's original process after Resume.

Fault 1 restores the fixed workflow snapshot in the current fixture and fails at the post-grant workflow read.
Fault 51 removes the unfinished-task hold from the update round, so the replacement is launched while launch 1 still holds its work.
Fault 52 lets a workflow start launch after it stored the claim of an issue that left the workflow, so the held child start launches before the child's own Todo.
Faults 53 and 54 are the product faults that earlier map commits wrote over faults 4 and 6; fault 6 again holds the patch that its map row names. Faults 4 and 5 are retired: they patched logs of an older evidence control script that the map never held, so they could not apply. Faults 42 and 43 test the same two refusals (an absent required case and a run at another revision) on the checker.
