- Fault 1 (restore idle shutdown; lost quiet agent): the list maps it to the config test TestARetiredTimerKeyLoadsWithOneWarningAndConfiguresNothing / worker_silence_minutes=45, but that test sees only a key that configures something, not a lost agent. The negative control asks to detect the lost quiet agent, so the mutant restores the idle shutdown in the idle pass (an issue still in the workflow whose live agents were quiet for 45 minutes goes to the pod close) and TestTheIdlePassLeavesAQuietAgentAndItsSiblingRunningUntilTheBacklogMove detects the queued end_session rows of both quiet agents.
- Fault 2 (plan edit treated as cancellation): the mutant makes settleTaskDelivery treat a running task whose plan text changed as a task that left the plan; TestAPlanEditOfTheRunningTaskStartsNoSecondProcess detects the second launch.
- Fault 3 (project pause terminates an active agent): the mutant is in the synchronous projectPause.Paused effect, which runs before the pause API answers, so the test's check right after the pause sees it; an outbox-based mutant would race that check. The daemon's pause names no stop claims, so the mutant ends every supervised claim.
- Faults 4 and 5 (omit either launcher shutdown after the Backlog move): the product has two shutdown paths in supervise endSession, one that ends an idle agent and one that cuts a working agent's turn and ends it. Fault 4 skips the idle/ready path and TestTheIdlePassLeavesAQuietAgentAndItsSiblingRunningUntilTheBacklogMove detects the quiet agent still alive; fault 5 skips the working path and all five subtests of TestABacklogMoveCutsTheTurnOfEachWorkerItStops detect the worker still in its turn.
- Fault 6 (accept the former task-stop operation): 6.patch is the same product change as v-retire-task-stop/1.patch (the retired route reads the body and applies the task stop again), with the Expect line of TestRetiredTaskStopRefusesWithoutReadingTheBody.
- Fault 9 (start backlogged work on an approval alone): the map's T3 and TestFreshSpecApprovalLeavesTheRootParkedUntilThePersonsTodo have no func at this commit. The successor chosen is TestAStoppedRootNeedsAnAuthorizedTodoEvenAfterSpecApproval (admit package), which plants a person's spec approval on a root the person stopped at Backlog, then the daemon's todo with no person attribution, and asserts the root stays stopped. It is not in the map, so a treatment row is added with the control row. TestAnAnswerOnAStoppedRootIsKeptForTheArchitectThePersonsTodoStarts plants an answer, not an approval, and the negative control names only an approval. The mutant accepts any daemon todo as an authorized move in TodoMoveClearsStop.
- Question for the check owner: by design (TodoMoveClearsStop doc and outbox handoverApprover), the daemon's handover todo that the outbox matched to the person's current approval of a stopped root's primary spec counts as the person's own todo and resumes the root. The check text says an approval on a parked root starts no session. The reading taken here is that an approval without that person-attributed todo must not resume the root.
- Fault 7 (restart completed implementation on resume): the mutant is on the Dispatch side, in packages/envoy/internal/dispatch/workflowstore/task_release.go clearTaskCustody. The daemon reopens each slot that its stop released (reopenStoppedTasks, then OpenTask), and Dispatch decides there whether the finished attempt's result stays with the slot. The mutant drops `decision == report.TaskPass || held.Delivered` from that keep, so the reopened implementation slot is ready again. The test's Dispatch is built from ./cmd/dispatch (testbuild), so the envoy module change is compiled into it. No daemon-side place expresses this fault, because Dispatch readiness controls task launches. In 7.base.log the case passed, and the package rc=1 comes only from the binary's sqlcheck step after the tests.
- Fault 8 (start backlogged work on project resume): 8.patch opens each guard on the one resume path, and it is one fault. The only assertion it fails is the test's no-backlogged-issue check, "the resume launched the backlogged issue's worker 1 times, want none". Base and patch runs are at origin/infra-3570/faults-01 (8.base.log, 8.patch.log; a first run is 8.patch.run1.log). The Backlog move during the pause leaves three things, and each one alone prevents a launch after the resume. First, the issue's stop: the task reconcile releases the task, and the task launch hold refuses. Second, the issue is out of the workflow (status backlog, phase done), so the admission pass that the resume runs frees its slot, and the task graph reads the issue as not admitted. Third, the root's linger: the resume lets out its linger_close, which reserves the tree cleanup, and the task start then refuses ("the cleanup of tree ... has begun"). The patch has two hunks. In workflow/resume.go projectResumed, the resume lifts the stop and the linger of each stopped issue of the project. In admit/admit.go releaseSlots, the admission keeps the slot of an issue in Backlog. Each part is needed. With the stop lift alone (8.try3.patch.log), with the stop and linger lift and no slot hunk (8.try-resume-only.log), and with the stop lift and slot hunk but no linger lift (8.try-no-linger.diag.log: the launch is refused at the tree cleanup), the case passes. Earlier tries that stayed green: the resume sends an unfinished or exempt spawn to each claim (a task claim is launched only by a task start, and a pending task launch holds the gate). The same spawn with that gate opened is then refused by the claim's stored stop mark in the launch check (8.try-supervise.diag.log: start row 2 at or before stop row 16). The task reconcile and the task launch hold ignoring the stop (8.try4) also stayed green.
- Fault 9 target: the test is not in the map. Any shard of admit_test runs a test named by -test.run; admit_test_shard_5 is the natural shard estimated from go test -list order with the one-position offset that the map's two other admit rows show against that list.
- TestAPauseWithNoIdleReleaseResumesTheWorkflowsWorkAndNoBackloggedIssue needs a JetStream NATS server outside Bazel (LEGION_TEST_NATS_URLS and LEGION_TEST_NATS_MONITOR_URLS); its logs come from runs against a private nats-server 2.15.4 started with -js.
- Text sentence 10 of the check has no passing treatment on main, because of a product gap: packages/daemon/internal/workflow/gate.go:583-590 queues a person-handover todo write when a person approves a parked root. A runner-none treatment row names this gap. Lines 862-872 of TestAStoppedRootNeedsAnAuthorizedTodoEvenAfterSpecApproval assert that contrary todo write. They will change with the gate correction for a parked root. The fault 9 control row and the treatment row on that test stay as they are. The check stays open until that correction is on main.
Words under test: "[words: text, sentence 10] [words: text, sentence 11]"
- `none` row `TestAPersonsApprovalOfAStoppedRootIsKeptForTheArchitectOfItsPersonsTodo`: no commit in this repository ever held that name (`git log -S` over `packages/daemon/internal/admit/{parked_root_answer,issue_stop,stopped_root_answer,parked_decision}_test.go` and `packages/daemon/internal/daemon/notice_exceptions_test.go` returns nothing for `ApprovalOfAStoppedRoot`). It is a map name with no function behind it, so its sentence is split over two live tests, each added as a treatment row:
  - `TestAStoppedTreesSpecDecisionIsKeptOnceForItsNextArchitect`, `packages/daemon/internal/daemon/notice_exceptions_test.go:198` (renamed from `TestAStoppedTreesSpecDecisionGoesToTheControllerOnce` in commit 1a4d796846c7, 2026-12-31). A person's `design-approved` of the stopped tree's spec is run through the outbox: line 226 requires the notice finished with exactly one relay, line 229-231 requires no controller notice ("queued %d notices for the controller, want none"), line 232 requires the log line "outbox parked decision kept for its tree's next start", and lines 246-250 require exactly one kept decision of kind `DecisionDesignApproved` naming the approval's ref, actor and version. That is "kept, nothing opened or started".
  - `TestARootReadmittedOnAnOlderApprovalIsToldBothVersions`, `packages/daemon/internal/admit/parked_decision_test.go:441`. The parked root is re-admitted with a kept `DecisionDesignApproved`: line 484 requires the architect's start task to name "dispatch://LEGION-ROOT/spec (design-approved by user:alice)" exactly when the decision was kept, and lines 492-495 require the kept approval pair to stand until the start is delivered. That is "the authorized resume uses the retained decision". Its sibling for answers, `TestAnAnswerOnAStoppedRootIsKeptForTheArchitectThePersonsTodoStarts`, is already row 21 of the map.
  - Pass logs: `/work/faults/coverage/logs/v-stop-resume.kept-spec-decision.log` (PASS 4.49 s) and `/work/faults/coverage/logs/v-stop-resume.admit-approval.log` (PASS 5.57 s).
- `none` row `TestFreshSpecApprovalLeavesTheRootParkedUntilThePersonsTodo`: also a name no commit held. Its sentence "an approval alone starts no backlogged work" is asserted by `TestAStoppedRootNeedsAnAuthorizedTodoEvenAfterSpecApproval`, `packages/daemon/internal/admit/issue_stop_test.go:846`: lines 876-879 require the root to stand at the same generation, still stopped by itself, after the approval and a daemon todo ("want the same stopped run"), lines 883-886 require a new generation with no stop only after the person's own todo, and lines 887-891 require every member to stay held. That test is already treatment row 30 of this TSV (target `//packages/daemon/internal/admit:admit_test_shard_5`) with its control row 31, so no row is added for it; the `none` row is dropped as replaced. Pass log: `/work/faults/coverage/logs/v-stop-resume.admit-approval.log`.
- Plainly, what nothing asserts: no test asserts the literal words "an approval on a parked root does not change status", because the product does the opposite on purpose. `packages/daemon/internal/workflow/gate.go:583-590` queues `record.PersonHandoverStatusWrite("todo", <observed status>)`, carrying the approval's event sequence, whenever a person approves the primary document of a handed-over parked root (`intake.DispatchArtifact.MayQueueHandover`, `packages/daemon/internal/intake/facts.go:521-531`). `TestAStoppedRootNeedsAnAuthorizedTodoEvenAfterSpecApproval` asserts that queued write exists (lines 862-872, "approval of %s's primary spec queued no todo naming its event sequence %d"), and `TestARootAPersonsApprovalHandsOverIsToldNoStaleApproval` (`parked_decision_test.go:820`, line 848) asserts the handover write is the only status write. The approval therefore does ask Dispatch for a status change; what no approval does alone is start a session, and that is what the rows above cover. `TestARefusedPersonsHandoverIsWarnedAndKeptForTheTree` (`packages/daemon/internal/workflow/person_handover_test.go:485`) covers the other branch: when the root's status changed after the approval, nothing is queued and the decision is kept instead. The owner of this check should decide whether the words must change or the product must.

## Joined scenario test

## Tests
- Joined story, check-cases and main: packages/daemon/internal/daemon/stop_resume_joined_test.go,
  TestAStoppedRootKeepsItsLiveTasksUntilBacklogAndResumesOnlyOnThePersonsTodo (prefix srj). Real scratch
  Dispatch, controlled runtime, two roots R (the story) and P (the eligible start, then the Icebox root).
- Approval variant, PR #23348 head only: packages/daemon/internal/daemon/stopped_root_approval_joined_test.go,
  TestAPersonsApprovalOfAParkedRootsSpecWaitsForThePersonsTodo, subtests backlog and icebox (prefix sra).
  Its rows enter the map when #23348 is on main.

## Sentence to assertion (final joined file lines)
1. The quiet agent and its sibling stay active until Backlog: premise polls 380-398 (both live, quiet past
   the former timers); the idle pass queues nothing, 411.
2. The launcher ends both original launches: Release of each exact original process and claim queued with
   its session kept, 530 (quiet) and 535 (in-turn sibling and review); durable launch end and process gone, 544.
3. Tasks stay in the plan: 562.
4. No replacement during Backlog, restart and answer: 570 (after Backlog, restart and answer).
5. Former task stop refused without reading the body: 423, 426; attempt and launch unchanged, 433.
6. Edit leaves the running attempt, next attempt takes text and model: 449, 458; next attempt 733.
7. After the person's todo, unfinished work continues at its task and finished implementation does not rerun:
   679, 690, 733, 746.
8. Pause keeps the live agent: 494, 499.
9. Resume starts no backlogged work: 589, 592, 598; eligible start held during pause, 577.
10. Answer on parked roots: Backlog R, 628-641; Icebox P, 778-794. Approval on the parked Icebox root: no
    ask, 807 (check-cases stops at the gap below). Approval in Backlog and Icebox on the PR head: variant 146,
    150, 153, then the person's todo resumes it, 175.
11. Resumed architect receives the retained answer: 664, 667.

## Controls (joined test, check-cases; cluster round 2 on the final file)
Cluster round 2 (build cluster runs 20270102T125925Z-<ref>-<id>): check-cases base PASSED 36.9 s
(20270102T125925Z-ff22037b769a-dedc), main base PASSED 42.1 s (20270102T125925Z-0f57045f095c-3d1a), both under 60 s.
- 1 (1.patch, census diff, broader Expect): red at 411, expect-match (20270102T125925Z-ab557b4f2ad7-fd9b).
- 2: red at the edit hold 453, expect-match (20270102T125925Z-f97be5b5dcb3-35bb).
- 3: red at 494, expect-match (20270102T125925Z-7c80ac79d7fb-7e5d).
- 6: red at 423, expect-match (20270102T125925Z-55e41bb2d50d-19fa).
- 7: red at 679, expect-match (20270102T125925Z-3613ce405c35-9327).
- 8 (8.patch, census diff, Expect gains one alternative for the readmitted issue): red at the resume
  hold 587 (message built at 592), expect-match (20270102T125925Z-e37c8f773d4f-ef06). The faulty resume lifts
  the stop but launches nothing.
- 4 and 5: census 4.patch and 5.patch leave the joined test green (another launcher path still ends the
  claims); their rows stay on the older test. The joined test has 4b and 5b for the same words (below).
- 9 on the PR head (9.pr23348.patch opens the three guards of #23348): red at variant 160 in both subtests,
  expect-match (20270102T121647Z-e2db32305442-45e3); PR base PASSED 19.9 s (20270102T121647Z-d7aee7eba83f-09fd).
Build run receipts. Artifact: gs://theorem-build-io-us-central1/results/legion/<run>/artifacts.tar.gz; run, artifact sha256:
- check-cases base: 20270102T125925Z-ff22037b769a-dedc 376a4f84b750d797b7e16ac3b6954d88a781bc5e88d1806502153a36df9a0a32
- main base: 20270102T125925Z-0f57045f095c-3d1a 8a6aeba1c841e62f2ebceacfd8a9bebf517858622b654029d8f31cb1317f5496
- control 1: 20270102T125925Z-ab557b4f2ad7-fd9b fe7c4110b5f681719b079c41ab0f1fc84bbce2828663075301392983b135cb35
- control 2: 20270102T125925Z-f97be5b5dcb3-35bb 9eb84e5c513a25cc1e37403f88ff16d47fcaea27c60a3aec7ff89b731d772b20
- control 3: 20270102T125925Z-7c80ac79d7fb-7e5d 7967fac2da63603679cd33d00c1f618e72eb2a3d8eb5732a8ab6e32d2e6d7491
- control 6: 20270102T125925Z-55e41bb2d50d-19fa 6216f541c598b4a88f928c114624589e1793878346ecf047e23638633b5cb2f9
- control 7: 20270102T125925Z-3613ce405c35-9327 238291fee450b7989270cbca1b3279464ce6b6125d774bd3e449353d008476e8
- control 8: 20270102T125925Z-e37c8f773d4f-ef06 ea46589c86e9f3016fc59ddb2cfc262b671525f553fee928272c69082a1d93c2
- #23348 base: 20270102T121647Z-d7aee7eba83f-09fd 719d246cdacf043ec72f256add1356c06488a9f6cd3793521515b002329092ad
- #23348 control 9: 20270102T121647Z-e2db32305442-45e3 8784faeac94b9e340695ca201329db36e9ff8fbd730d3b33e1e921e9f1a51f6e

### Controls 4b and 5b (joined test)
Why census 4 and 5 stay green: after the Backlog move three launcher paths end a task claim. The session end
(daemon/outbox.go:4709 -> supervise endSession) ends it at once. The census guard skips that end, but the
typed-plan reconcile's Release action (daemon/task_reconcile.go:3686 -> task_launch.go:1692, 1927, 2587 ->
supervise StopTaskProcess, machine.go:1548) then stops the process and queues the claim with its locator
kept, and the tree close after the linger (outbox.go:4769 or 5046 -> supervise treeClose, table.go:2280)
releases it. q is idle at the Backlog move, and a and the review are in their turns (claim state logged
at the move), so the story needs no change.
- 4b.patch: the census 4 guard in endSession, plus the same guard in StopTaskProcess and in treeClose (idle
  task agents). Red at the quiet agent's shutdown assertion (message built at 530), expect-match.
- 5b.patch: the census 5 guard in endSession, plus the same guard in StopTaskProcess and in treeClose.
  Red at the in-turn sibling's shutdown assertion for task a (message built at 535), expect-match.

Cluster, test file unchanged (check-cases eff142a16868, main 32c139cd9a49):

| case | run | result | artifacts sha256 |
|---|---|---|---|
| check-cases + 4b | 20270102T141727Z-cb19a7596bfb-a43b | FAILED 54.6 s, expect-match | 25a007a696fee0495e81861a48f29f76ce364323d12841ce52040928409f50ba |
| check-cases + 5b | 20270102T141727Z-3571a809488b-221c | FAILED 55.8 s, expect-match | ddff09026d027932f69ddb2294a1fd4ab366c8bec915f269a34abbdd7e1c5e29 |
| check-cases base | 20270102T141727Z-938ebbbee392-2245 | PASSED 44.6 s (test 42.7 s) | 2ffa133277029646db2b0671e6521eb7d8065b6270b18afbd1e3c746f7897e39 |
| main base | 20270102T141727Z-05326c703aaf-6c61 | PASSED 34.3 s (test 32.8 s) | 758be6322df317a571ffbb19819949678b383d2fda18311a837603e969df0229 |

Controls 1, 2, 3, 6, 7 and 8 keep their round 2 results: the test file did not change.

## Finds
- check-cases: packages/daemon/internal/workflow/gate.go:583-590 queues a todo write on a person's approval
  of a parked root (the existing runner-none gap row stays). PR #23348 closes it.
- No other product gap found.
