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
The counted run is at the final repair head.
