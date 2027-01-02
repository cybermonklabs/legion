- 3: mutant in supervise taskProcessDied: the loss of a task's process fails (suspends) the claim instead of queueing it for its next start; T3 fails at its first death check (state=failed, want queued with the observed end).
- 1: mutant in the daemon's periodic sweep (sweepOnce): a claim in a turn whose last turn started more than 45 minutes ago has its process stopped, i.e. the idle shutdown restored. TestTheSweepEndsNoWorkerForItsSilence fails at its runtime-call check (3 Stop calls, want never). The list's guess T6 (TestARowOfTheIdleReleaseOrItsBackstopIsRefused) only refuses to decode wire rows an older build wrote; it does not observe the quiet agent, so it is not used (its base run passed: 1.base.log).
- 7: existing_case. TestARetryQueuedBeforeAStopTakesNoWorkAfterTheResume/control:_the_stop's_fence_removed plants the fault itself: it clears the stop's fence (stopped_start_row) on the stopped claim, so a start row from before the stop (the old authorization) is run, and it requires that the start launches the claim (issue_stop_old_start_test.go:121, launched must equal !fenced). Its sibling the_stop's_fence_kept requires no launch. Both ran and passed (daemon.base.log). No patch is written, since this case already detects the launch.
- 2: mutant in supervise deliverNow: a task delivered to a ready agent is held while another machine of the same issue is in a turn (a package-level registry of delivering machines). Both subtests fail at supervisor_test.go:706 (the tester was prompted [] while the implementer's turn was open).
- 4: mutant, kept together with the existing control_case row. The restored claim is a built-in implementer and the lost role belongs to a task that has no claim at boot, so a refusal inside supervisor.restore cannot see the missing role. The mutant therefore expresses the fault as 'the daemon stops starting valid work when a role is gone': in launchSelectedTask, once any claim of the issue is exhausted as launch_refused (the later task's role is undefined), the daemon starts none of the issue's other tasks. the_later_role_left_the_repository fails at task_launch_boot_lost_role_test.go:145 (only the implementer of before the boot was started, want the tester too). The control_case row (the case plants the missing role at boot and passes, daemon.base.log) is kept as check-cases has it.
- 5: mutant in api.InTurn: an exhausted claim (a failed launch) counts as in a turn, so the daemon's state view reports the failed launch as a running agent at work. Both subtests fail at the state-view assertion (task_launch_failed_not_running_test.go:102; Go reports it at the helper's call lines 25 and 29 because failedTaskLaunch calls t.Helper). The view's only wrong field is InTurn (true).
- 6: mutant in supervise endSession (end.go:83): the Backlog end of a claim in a turn takes the task back and records the session as ended with the stop marked made, but never asks the launcher to stop the process, so the original agent survives. a_backlog's_end fails at end_test.go:122 (Stop calls = 0, want 1); its sibling control:_another_end still passes. Base: 6.base.log (supervise package).
- 8: mutant in taskStart.confirm (task_start.go): when the confirmation of a launch cannot reach Dispatch, the daemon sends a turn-cutting end to every claim of the issue that is in a turn. During the first outage the writer's turn is cut, and the test fails at its keepsWriting check (task_launch_custody_outage_test.go:137, reported at line 158 because keepsWriting calls t.Helper): the writer is no longer the same process in the same turn.
- 9: mutant in confirmTaskLaunch (task_launch.go): when Dispatch refuses or does not answer a launch confirmation, the daemon takes the launch as confirmed with the placement it asked for, so the new agent starts and takes its task without Dispatch's confirmation. TestTaskLaunchDoesNotSpawnUntilDispatchConfirms fails at line 202 (the refused confirmation started 1 processes). Deleting `case !f.Confirmed` in taskgraph NextStart was not used: it would panic on the nil placement, which is no proof.

## Joined scenario test

Status: the treatment is green on the cluster on check-cases eff142a16868 and on main 1f178c2d18ba (-race). Each control row 1, 3, 4, 5, 8, 9, 10, 11 is red on the cluster at its own Expect. File: packages/daemon/internal/daemon/ctl_combined_story_test.go. Target //packages/daemon/internal/daemon:daemon_test_shard_39.

Changes in the last round: control 4 now fails first at the tester relaunch (the architect-notice check moved after it). Controls 2 and 6 do not reach the story (2.patch holds deliverNow, and the story delivers through sendPendingBy; 6.patch holds one of three redundant stop paths). So 10.patch plants fault 2's words in supervise sendPendingBy, and 11.patch plants fault 6's words in all three stop paths (endNow, treeClose, endTaskGrant). They have fault ids 10 and 11. The old rows for 2 and 6 stay; no story rows for 2.patch or 6.patch. No patch is proposed for 7 (see Control 7).

### Sentence to assertion (story file lines)

| Line | Assertion |
|---|---|
| 400 | the sweeps ask no Stop of the quiet worker |
| 405 | the quiet implementer is kept |
| 435 | launch 1 death queues the tester with its observed end |
| 445 | the tester is prompted at once, once |
| 450 | the tester restarts |
| 455 | the implementer stays in its turn |
| 479 | the failed launch is exhausted |
| 495 | the state view shows no turn for the failed launch |
| 504 | Dispatch after the failed launch |
| 296 | the Backlog move asks the launcher to stop the implementer |
| 302 | the stop sets the start fence |
| 314 | the architect launches on todo |
| 350 | the start queued before the Backlog move starts nothing |
| 356 | the old report is refused or historical |
| 258 | the resume gives the build a new attempt |
| 611 | the refused launch is recorded as refused |
| 581 | the architect is told, the controller gets no copy |
| 653 | the tester relaunches after the boot |
| 657 | the tester keeps its attempt and session |
| 617 | ctlCombinedKept: other agents keep their process |
| 671 | Dispatch is asked to confirm |
| 680 | the writer keeps its turn during the outage |
| 690 | no stops during the outage |
| 693 | no start before the confirmation |
| 717 | the model-gone refusal |
| 732 | the in-place correction is logged only |
| 749 | one start after Dispatch answers |
| 754 | one confirmed launch |
| 769 | the writer after the outage |
| 759 | two notices, no copy |

### Cluster evidence

| control | patch | patch sha256 | ref | run id | artifact sha256 | test time | result |
|---|---|---|---|---|---|---|---|
| base | - | - | 2a2ff1c25626df48098135ea837e376ab009466e | 20270102T140212Z-2a2ff1c25626-7f76 | 0e2bb8d2b096d1dbdbad653ebd2bfa42d0752091b595d46c3786967f92cff30a | 48.47 s (Bazel 50.0 s) | green |
| main | - | - | d940dfa3d4ff39027a92aafffde36db8ac938782 | 20270102T140212Z-d940dfa3d4ff-da1a | b7cf242f744d6f7d15b468262b8036f5784a9674afe20ea5ec5dd78c6d6e7c23 | 40.19 s (Bazel 41.6 s) | green |
| 1 | 1.patch | 3828c76dbdc75b9fa177c97eb7c83001a617af28d03d593f1198620e7bc09a1c | 6d19efff0f03613e3c5f710f38b342d542f16b19 | 20270102T140214Z-6d19efff0f03-f31d | 9034c5c83712990e3fc8df6996b0d7ed8356643264a95ac8b9cffa8d44a879a1 | 14.01 s (Bazel 15.4 s) | red at its Expect |
| 3 | 3.patch | d2f26fd2e3a2676a7a13980d29b7f7531416be99c21700583ddff04d687e1ece | 7aca34e662951970b31d2968155d8e61ae10e1ed | 20270102T140215Z-7aca34e66295-853f | b1f6ded80d686e047493e20641171aaa03e6739ac529563b042d39ed2eb0be4d | 14.31 s (Bazel 15.8 s) | red at its Expect |
| 4 | 4.patch | ee28b233043c94ed13d30edb4c639c7e42a4712c5704c58b22536cfbc518112d | 0c56585a01b1df0e0931316d527e06e18ec7d552 | 20270102T140217Z-0c56585a01b1-991f | fca721f2c1b64a1d84cde6b52e9f1b526004ab91cdb803a11afbca40720eec80 | 63.41 s (Bazel 65.5 s) | red at its Expect |
| 5 | 5.patch | aa3806b2b1a074aef22f333ca6f29f98d3591eb90110214162ffc60600be012c | a45037b6eb1417a7e60da602ed688b2fb22ef47c | 20270102T140219Z-a45037b6eb14-8fe5 | b42a8ee4c2d4c8cd349412768ede8b9cc526af93b707e8c2d1ff3575d9ff3879 | 20.96 s (Bazel 22.4 s) | red at its Expect |
| 8 | 8.patch | df2775d7700c0c2cea62eaf443c4c856538a7ab2281dfc1cb389fbc8171f2806 | 19fb855802543b0eb3183eb130a3029af62a0a13 | 20270102T140222Z-19fb85580254-18dd | d25ddaca742d53252c44ee5babceb1d1368048116e86fa366f1797542f40fe61 | 38.14 s (Bazel 39.7 s) | red at its Expect |
| 9 | 9.patch | 2c8293ef540f6b773e5d8c25283274ab0fc3a610914ae3406de25e2fdde4946b | 2078719639b8dffdfbb966c5cf9edfc0f203fc02 | 20270102T140228Z-2078719639b8-0f98 | 06115580adef6850da7b1d3f9b62ec1d84aa18949f7c1d578844f1639d6de3ef | 41.30 s (Bazel 43.1 s) | red at its Expect |
| 10 | 10.patch | 55b60e04bede263c222f207893896e83453e705fcf62abfa7da1178320f5561a | aac94992712993c7bc12313f765e222e1014ff5d | 20270102T140229Z-aac949927129-80d3 | b57fe4254436f7faf3919a76d14d06cde8d34616ba830a24addee928c23c1fd8 | 34.56 s (Bazel 36.0 s) | red at its Expect |
| 11 | 11.patch | fe8d26b39832ebce32725d5f4e5376d6c6780e2e1db162b318ac421d743e3134 | 28e41ea21e4248bcd4519c86c8c3fd5f9604f729 | 20270102T140229Z-28e41ea21e42-1655 | 9ba701adbd8c392a5a56bfdba7262a31513131f5387d321c83bcd933c693186b | 24.06 s (Bazel 25.5 s) | red at its Expect |

Each run's test.log (from its artifact) was judged with gocases.py against the Expect in the patch header.

### Control 7

Control 7 (no patch; the same holds for v-controller 14). The story's old start row cannot reach the stop fence as the only guard:
1. The story queues an outbox supervise start for the implementer's task claim below its stop fence (story lines 319-331).
2. First fence: packages/daemon/internal/daemon/outbox.go:4306-4331 (store.ClaimStartStop at 4312) finishes the row without acting.
3. Second fence: packages/daemon/internal/supervise/end.go:314 (Claim.StopHolds) and end.go:329 (stopHeldStart).
4. Third guard, which is not a fence: packages/daemon/internal/supervise/machine.go:2705-2718 (launchGated). For an exact task claim, only a task start launches it. A supervise start launches only an architect whose process ended (2715-2716). For the implementer it returns at 2718 with no launch.
5. The task form has its own fence: packages/daemon/internal/core/taskgraph/start_left.go:140-143 (a take reserved before the stop is held) and 162-163 (a found launch while the stop holds is held), with packages/daemon/internal/daemon/task_start_left.go:211 (LiftStopBefore). After the resume, Dispatch gives the slot a new attempt (packages/envoy/internal/dispatch/workflowstore/task_custody.go:142-165, Take inserts a new attempt). That attempt's take is reserved after the stop, so the fence lifts it correctly, and the old attempt is never started again.
Evidence: with both supervise fences removed (outbox.go start fence and StopHolds), the story stays green (36.05 s). The stop fence guards architect claims, which is what the census case TestARetryQueuedBeforeAStopTakesNoWorkAfterTheResume covers (issue_stop_old_start_test.go:85-151). To make the fence the only guard, the story would need an architect whose process ended, on an issue in the workflow, that the resume does not launch again. The story's resume launches the architect (story line 314), so a stale architect start would fall into the running claim (machine.go:2716 needs an ended process).

### Time

Time (local, no -race, instrumented run): rig setup 15.4 s (newConfiguredAttestationRig: scratch Dispatch and daemon boot, a shared helper), take 1.5 s, story 19.4 s. The only fixed negative wait in the story is line 348 (1 s). The other waits return when their condition holds. On the cluster the check-cases base took 48.5 s beside 9 other runs, and 48.9 s when it ran alone, so load is not the cause. The main run took 40.2 s. The story has no wait left to trim that would bring check-cases under 40 s: most of the time is the rig and real work. The test stays under the 60 s limit with -race. An unloaded base rerun took 48.88 s (ctc-base2, below). Control 4 takes 63 s because its relaunch check waits the full 20 s bound. It fails at its own Expect, within the shard deadline of 120 s.

### Product gap and the PR 23643 variant

The gap rows (words text sentence 9 and run sentence 16) stay: on check-cases a corrected plan version does not start the later task (the story asserts up to it at line 732, logged only). PR 23643 (head 81458b0a8e60) starts it with restartCorrectedTasks. After it merges, the story's in-place step will start the later task, and part 4 may change.
Variant (on the PR head only): packages/daemon/internal/daemon/ctl_combined_corrected_plan_test.go, test TestACorrectedPlanStartsTheRefusedLaterTaskOnceAndNoOtherVersionDoes (same shard). It uses the story's helpers: role gone, then a text-only version and a boot (stays refused), then a version that names a retired model (new attempt, refused again), then the corrected version (one start), then a replay and a boot (no second start), then a version while it runs (it keeps its process), then its report. Control: a patch that removes the restartCorrectedTasks call. Local on the PR head: green 31 s, control red at its Expect.
Variant cluster runs (PR 23643 head 81458b0a8e60, target //packages/daemon/internal/daemon:daemon_test_shard_39):
- ctc-pr ref 3f69a2b94ca452dacc3010b1c0d48eaa9dffcc6f: green, run 20270102T142156Z-3f69a2b94ca4-0c5d, artifact sha256 6ecf3b2733eb3c5f211f7bbfda22b0214c4cf4ad6ba754d454359ea2e6c76e75, test 35.85 s (Bazel 37.4 s).
- ctc-pr-c1 ref d8d85aff10f3756ce7f92040925cae4976c5996e (control-1 patch sha256 e3881f834d10804275d486e8b6d515a047869489ca76e73db817e2995ecf7264): red at its Expect, run 20270102T142154Z-d8d85aff10f3-fd85, artifact sha256 c48b8de53fd2d16a88a20e6f7ffb1127bc4e960d66525d2f1a9673dcf25bbd43, test 45.56 s.
Unloaded base rerun on check-cases (ctc-base2, same ref 2a2ff1c2): PASS, run 20270102T142507Z-2a2ff1c25626-a1ea, artifact sha256 93e257f4338208dc9f3242ccca0b2149e0f771a7d921cbff321970f656b45dab, test 48.88 s (Bazel 50.5 s). No wait bound was changed after the control runs, so the control runs stand.

Gazelle was not run: this pod has no Bazel cache and a fetch is too large for it. The BUILD file uses glob srcs with keep, and each import of the new file is already a daemon_test dependency. uncomment -check lists nothing, and go vet is clean on check-cases and main.
