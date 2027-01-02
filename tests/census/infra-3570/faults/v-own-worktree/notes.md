# v-own-worktree notes

## Shared patches
- 3.1.patch shows 3.1 and 4.1. The mutant makes A's tester wait while the issue's implementer claim reads working. TestAPhaseTaskGoesAtOnceWhileAnotherClaimOfItsIssueIsInATurn puts the implementer in a turn that it started (3.1, "while the implementer's turn was open"). TestABusyRecordedTurnHoldsNoOtherClaimsTaskAndEndsAtItsStreamsEnd puts the implementer in a turn that its busy agent runs on its own, which is how the daemon sees an agent's background job (4.1, "while the implementer's busy turn ran"). Each fault has its own test, row and failing assertion; the Expect line matches both messages.
- 3.2.patch shows 3.2 and 4.2 in the same way for A's reviewer (the same mutant with claim.RoleReviewer), with the two new tests below.

## Split faults
- 13 is split into 13.1 and 13.2: the words say an unparseable status is "neither a pass nor that failure" (the incomplete-index failure), two separate requirements. 13.1: the status is read as a pass (no build needed). 13.2: the status is read as an initialized index that is not complete. TestNextCodegraphStep separates them: 13.1 fails both "status unparseable" cases (got none), 13.2 fails only "status unparseable, no directory: init" (got index, as for an incomplete index, want init). Each failure line prints the text it could not read ("not json").

## Tests used that are not in this check's census rows (treatment rows added; each passes without a patch)
- tmux_test TestAPlansReviewPanesUseTheIssueWorkspace (1, 2).
- daemon TestAPhaseTaskGoesAtOnceWhileAnotherClaimOfItsIssueIsInATurn (3.1); TestABusyRecordedTurnHoldsNoOtherClaimsTaskAndEndsAtItsStreamsEnd (4.1; in the twin census).
- daemon_task_launch_roles_test TestAPodPlacementTheRuntimeCannotGiveIsRefusedToTheArchitect (8). T4's pod-placement subtest stays green with 8.patch: the tmux runtime also refuses a pod placement in task_launch.go runSelectedTask, task_start.go PodPlaceOnly and task_start.go checkConfirmed.
- workspace_test TestWarmCodegraphIndexBuildsAnIndexWhenTheCliIsOnPath (11): the second warm-up of one workspace is the joining session's read of the index that the first warm-up built; its failure prints the call record, which names the build subcommand ("index"). TestNextCodegraphStep (12, 13.1, 13.2): the words decide; they require that an incomplete index is not read as complete and that the failure names the state, and that an unparseable status is neither; the failure line prints the status text (the state "indexing", or "not json").

## New tests (rule 8; on branch infra-3570/tests-11, not on main; no existing test file changed)
- packages/daemon/internal/daemon/review_task_during_implementer_turn_test.go: TestAReviewTaskGoesAtOnceWhileTheImplementerIsInATurn (3.2) and TestAReviewTaskGoesAtOnceWhileTheImplementersBusyTurnRuns (4.2). Before them, the reviewer mutant left the whole supervise package and 224 daemon cases green; no test on main delivers a reviewer while the implementer is in a turn (the nearest, TestDefaultTestAndReviewRunTogetherOnTwoAgentsAtOneRevision, delivers it during the tester's turn). The daemon BUILD.bazel takes test srcs by glob.
- packages/daemon/internal/runtime/tmux/shared_attach_git_test.go: TestASharedAttachRunsNoGitCommand (9). A stub git first on PATH records each call; a tester and a reviewer spawn in the issue's shared copy must make none. Before it, the no-op checkout mutant left green: the tmux package (apart from the pod failures below), the daemon tests T4, T5, TestANeverPlacedSessionMatchesOnlyItsIssueWorkspace, TestAPhaseTask*, TestABusyRecordedTurn*, TestAPodPlacement*, Test.*Tmux.*, Test.*Pane.* (338 cases), and cmd/legion TestEveryRoleOfATaskReusesItsOneWorkingCopy. The tmux BUILD.bazel lists test srcs by name; the same branch adds the file to the srcs of tmux_test (its deps claim, execfile and shellprefix are already there).

## Pod limits, not faults (left out of the rows)
- TestHostReviewerUsesCompiledGitBehindTheWorkspaceWrapper fails in this pod without any patch: "review requires a compiled Git executable; set LEGION_GIT_PATH". The pod has no compiled git on PATH.
- In the tmux package, TestPaneShimCallersFindTheChildWithoutKernelLists, TestRealTmuxAPanesGitWrapperTrailsACommit and TestRealTmuxReviewerReadsTheRecordedDiffWithoutInterveningHistory fail without any patch (no compiled git; pane owner checks). TestRealTmuxAFailedStartIsFoundUntilItsWorkHasEnded timed out once in the full package run under load and passed alone with the 9 mutant in.
- The daemon package run of T5 ends FAIL without any patch from its sqlcheck summary ("12 statements sent under a tree scope"), while every test in it passes.

## Historical
- T2 (TestATaskGoesAtOnceWhileAnotherClaimOfItsIssueIsInATurnInItsBranch) came with the commit that removed the runtime's checkout at delivery (f1f7ec9db30); no older commit shows it failing.

## The joining-session arm
- The approved run's joiner arm (scripts/e2e/own-worktree-kind.sh and own_worktree_kind_live_test.go, commit 476103f32e8) is not on main or on the hand-in branch. Remote branches hold it (for example infra-3570/exact-workspace-checkout, whose PR #14213 is closed, and infra-3570/task-placement-snapshot, whose PR #13811 is closed); no open PR holds it. Faults 11, 12 and 13 are shown here with the workspace warm-up tests on main instead.

## Removed row
- v-own-worktree-combined.tsv had a treatment row on TestFirstMessageInIssuePod with target //packages/daemon/internal/daemon:daemon_test_shard_25. No Bazel target runs that test: it is in packages/daemon/internal/daemon/first_message_pod_kind_live_test.go under build tag `e2e`, and only scripts/e2e/first-message-pod-kind.sh runs it, on a kind cluster with a worker image. The //scripts:first_message_pod_kind_test_part_N targets run that script against stand-in docker, kind and kubectl commands, not the test, and no CI job runs the script. check_targets.py reports NO_TARGET for the row. The row is removed, as in v-pod-workspace. A runner `none` row would make the proof job list the whole check as "unavailable runner".
- The sentence the row served (the implementer, tester and reviewer run in the same issue working copy by default) is shown by the rows of TestAPlansReviewPanesUseTheIssueWorkspace (controls 1 and 2), TestAPhaseTaskGoesAtOnceWhileAnotherClaimOfItsIssueIsInATurn (3.1), TestAReviewTaskGoesAtOnceWhileTheImplementerIsInATurn (3.2) and TestASharedAttachRunsNoGitCommand (9). v-own-worktree.tsv never had the row, so the two maps now name the same tests for that sentence.
