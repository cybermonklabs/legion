# Child fixture comparison

The migration diff at `a7537aa6^2..a7537aa6` and the archived Bazel run at `ba5f4cfa1bd2` identify 53 original roots and two supplements.
The archived test XML and verbose test log contain the same 283 descendant paths.
The 283 comprise 262 leaves, 20 named groups and the outer `register_gate's reads` wrapper.
The wrapper appears once in both records and has 149 descendants of its own: 137 leaves and 12 groups.
The reported count of 263 leaves would count the wrapper among the leaves. No additional leaf name appears in either record.

Four of the 53 original roots come from the migration diff outside the 51-root historical run. They are `TestAHeldChildOfALingeringTreeReentersOnItsOwnLaterTodo`, `TestAReadmissionWhileTheReviewersOwedStartIsUndeliveredReadsTheChildsTasksAndQueuesNoStart`, `TestAReviewerReceivesItsTaskAndMessageWhilePodReplacementIsPaced` and `TestNativeReconcileStartsUnrelatedWorkWhileProductionIsPending`.
Three separately named comparison roots are outside those 55: `TestAControllersTodoOfAStoppedChildTheReconcileReadPastALaterStatusEditResumesItOnce`, `TestALostBacklogMoveStopsTheIssueWhenTheIntakeGivesUpItsEvent` and `TestARootsResumeStartsNoDescendantAndAChildsOwnTodoResumesIt`.

The `none` rows in the census keep the original paths, including those whose current counterpart uses a different assertion. Each such row points to its archived source, the approved requirement or verification block and the current test case. This comparison proposes a change to [v-child-fixtures at version 165](https://dispatch.theorem.dev/issues/INFRA-3570/artifacts/verification-md#b-v-child-fixtures@v165). It leaves the approved check and its protected repeat in force. The archived run and the separate comparison at `617db7a92a6e` supply historical identities. Development results come from named Go events on the correction revision.

## Retained test names with changed assertions

The current child-start tests check admitted and in-progress status, a queued or resumed architect claim, and the release or readmission fence that controls the first process launch. Their former phase assertions name positional planning, which the task workflow no longer enters just to start an architect. [Requirements 31 and 42 at version 203](https://dispatch.theorem.dev/issues/INFRA-3570/spec@v203)

The pause tests check that live workers keep their sessions, that held work survives restart, and that Resume publishes the held role message once and leaves its original process in place. `TestPauseHoldsAcrossRestart` waits for the outbox row to settle and checks the accepted publication after advancing the clock. Fault 38 sends a second copy. [Requirements 20, 36 and 39 at version 203](https://dispatch.theorem.dev/issues/INFRA-3570/spec@v203)

`TestProjectReleaseWaitsForAPodUpdateSweepInFlight` preserves release ordering while the current product reports deletion without inspecting the workspace. `TestTheGenerationBoundsUpgradeLetsTheSettleEndAStaleRun` preserves the migration assertion and checks that the daemon refuses the old positional move after the native import. The census includes the zero-workspace-read and authorized native return controls. [Image drift verification at version 165](https://dispatch.theorem.dev/issues/INFRA-3570/artifacts/verification-md#b-v-image-drift@v165) · [Workflow upgrade verification at version 165](https://dispatch.theorem.dev/issues/INFRA-3570/artifacts/verification-md#b-v-workflow-upgrade@v165)

### Product gap

`TestAControllersTodoOfAStoppedChildTheReconcileReadPastALaterStatusEditResumesItOnce` retains the direct controller input. The historical fixture also replays a committed daemon-authored Todo with `role=controller` in the stored asker and no person. `packages/daemon/internal/daemon/task_reconcile.go:2366` and `:2698` restrict that recovery path to a person identified in the asker, leaving the old input without the historical child resume. The native test at `packages/daemon/internal/daemon/issue_reconcile_test.go:911` exercises a direct controller status event and cannot stand for the stored-proxy case. [Requirement 20](https://dispatch.theorem.dev/issues/INFRA-3570/spec#b-w-in-flight@v203) · [Requirement 53](https://dispatch.theorem.dev/issues/INFRA-3570/spec#b-w-engine-replay@v203)

## Design-gate registration

`TestTheRetiredGateRouteRefusesEveryArchivedRegistration` sends every archived registration request through the daemon HTTP router with the original issue, document and basis identifiers, versions, and reason. Its Dispatch stand-in has the corresponding reviews, actors and document ownership. Each of the 137 leaves checks `410 ROUTE_REMOVED`, no Dispatch call, and no committed fact, outbox row or gate. The archived paths whose names contain a comma map to current paths without the comma because the census uses it to separate subtests.

`TestSelectedTaskTakesOnlyAPersonsDesignApprovalOrItsCarry` takes the same approval maker inputs through Dispatch and checks the grant or refusal and stored attempts. The frozen-version cases exercise document ownership and version selection. `TestSelectedTaskWaitsForFirstApprovalOfItsCitedSpecVersion` runs a real person's first approval through the open request. It checks that the cited version admits the same task only after the answer commits. These are the successors for approval-based authorization under [Requirement 37](https://dispatch.theorem.dev/issues/INFRA-3570/spec#b-w-approval-transition@v203) and the [approved gate and approval observations](https://dispatch.theorem.dev/issues/INFRA-3570/artifacts/verification-md#b-v-approval-basis@v165). Faults 8, 9 and 34–36 exercise the retired reply and its lack of effects. Faults 15–26 exercise Dispatch's approval decisions.

## Re-parent seed

`TestTheReparentSeedTellsTheRootItStaysItsOwnTreeWithNoDispatchRead` serves each of the eleven archived parent approval inputs and drives the same re-parent seed. Each leaf checks zero Dispatch calls and one exact own-tree message to each recipient after delivery and after replay. Faults 10, 11, 33 and 37 exercise the read, obsolete instruction, replay identity and parent-tree delivery. The own-tree message uses the no-gate behavior from [Requirement 37](https://dispatch.theorem.dev/issues/INFRA-3570/spec#b-w-approval-transition@v203) and [v-approval-basis at version 165](https://dispatch.theorem.dev/issues/INFRA-3570/artifacts/verification-md#b-v-approval-basis@v165). The product change describes why that seed has no approval read. [Pull request 18784](https://github.com/cybermonklabs/legion/pull/18784)

The fixtures decode the archived requirement and verification blocks through the current Dispatch client before exercising retirement. Fault 39 consumes a byte of the request body before returning 410. `TestTheReparentSeedTellsTheNewParentTreeRootOnce` separates the immediate parent from the root of its tree and checks the root's message after delivery and replay. Fault 40 sends the notice to the immediate parent.

## Child admission and actionable notice

`TestAChildsStartTellsNoArchitectAboveIt` exercises working and failed immediate parent architects. Both cases check the recorded child admission, one launch, initial catch-up and no routine ancestor notice or phase wait. Fault 12 restores the routine notice. `TestAChildArchitectsRepeatedFailureReachesItsImmediateParent` checks that an actionable failure still goes to the immediate parent. Fault 32 suppresses it. [Infrastructure issue 8378, Requirement 2 at version 13](https://dispatch.theorem.dev/issues/INFRA-8378/spec#b-r-no-act@v13) · [Requirement 62 at version 203](https://dispatch.theorem.dev/issues/INFRA-3570/spec#b-w-engine-exhausted-outage@v203)

## Failure hour and re-parent

`TestAChildsArchitectWhoseLaunchesSpendTheHoursBudgetIsResumedOnItsSessionWhenTheFailureHourEnds` checks the retained session, the new hour's retry budget and the case where the timer never fires. `TestAChildArchitectResumesAtItsOriginalFailureHourAfterRestartAndReparent` checks the failure hold across boot, moves the child to a new parent while the failure still needs action, then observes the timer and recovery. Faults 13 and 27–28 exercise a lost retry, a restarted deadline and a stale recipient. [Requirements 42, 49 and 62 at version 203](https://dispatch.theorem.dev/issues/INFRA-3570/spec@v203)

The initial loss and subsequent refused launch use distinct measured times. The restored hold uses the initial loss. Fault 41 sets the deadline from the later refusal.

## Former Stop and authorized status moves

`TestTheFormerStopLeavesTheSelectedDispatchTaskUnchangedBeforeLaunch` checks the unknown task, selected task and replay separately. Each request returns `410 ROUTE_REMOVED` without changing Dispatch workflow, launch custody, architect claim or local stop. The Backlog case observes the committed person event and preserved selection before launch. The Todo case observes a later person event and one first launch under the original task key. Faults 14 and 29–31 exercise the retired reply, unauthorized close through that route and failure to record the supported stop or release. [v-retire-task-stop at version 165](https://dispatch.theorem.dev/issues/INFRA-3570/artifacts/verification-md#b-v-retire-task-stop@v165) · [Requirement 36 at version 203](https://dispatch.theorem.dev/issues/INFRA-3570/spec#b-w-backlog-stop@v203)

## Additional lost Backlog move

`TestBacklogStopTheGiveUpsReadTakesTheStatusALostEventSet/a_person's_backlog` compares a missed Backlog event to a delivered one and checks there is no write. `TestEachWakeReadsWhatItsLossOwes/the_give-up_and_gap` checks the affected issue row and stop proof, zero listings and no unrelated history read. Those cases exercise the approved current-facts recovery in place of the old single read and generic repair log. [v-engine-replay at version 165](https://dispatch.theorem.dev/issues/INFRA-3570/artifacts/verification-md#b-v-engine-replay@v165)
