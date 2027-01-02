Faults 1-14 of v-wake-first-start (the same rows serve v-wake-first-start-combined, whose words are the same).
- Fault 1: mutant (1.patch). The limiter releases every wake at its own now, as a daemon without the wake change does, and TestNoMinuteHoldsMoreThanRatePlusBurst counts 40 releases in one minute. An older off-box run of this check (check version 99, commit 0390fead) also saw the pre-change build c3e34c8e fail unpaced-first-start on every first start; that run's script is not on main, so the patch is the proof that is mapped.
- Fault 2: STAYS_GREEN. The build check that refuses first-start records of another build lives in the off-box runner that the approved RUN restores from 16bde522 into the test job only (scripts/e2e/wake-pacing-plugin.sh and wake_pacing_first_start_live_test.go). No test on main reads first-start records or a build digest: the mapped TestTaskLaunchDoesNotSpawnUntilDispatchConfirms is about the confirmation before a spawn, and a search of the tree (first start, build check, candidate evidence) found no other. An older off-box run (check version 99, commit 3203d653) recorded that build check refusing the pre-change control's tree; that is a historical observation of the restored script, not of a mapped Bazel test, so it gives no row.
- Fault 3: STAYS_GREEN. Rejecting a run of positional launches is the evidence rule of the off-box runner: positional (seeded phase) launches do not count as first-start measurements. The mapped TestBurstLetsItsFirstWakesGoAtOnce measures release times of a limiter, which has no kind of launch, and no test on main rejects a measurement made of positional launches (searched: positional, qualify).
- Fault 4: existing case (control_case, no patch). TestTaskLaunchDoesNotSpawnUntilDispatchConfirms plants the missing confirmation itself, twice: Dispatch refuses the first confirmation and the test requires no process ("the refused confirmation started %d processes"); later the test removes the confirmed report route from Dispatch's record of the launch and requires exactly one new confirmation ("... sent %d confirmation PUTs, want one") and no second process. The test has no subtests; it runs in the mapped shard and passed in the baseline run.
- Fault 5: mutant (5.patch). The daemon sends its launch confirmation under another ID than the launch's attempt.
- Fault 6: mutant (6.patch). The supervisor sends a bound task without asking whether its launch records the session yet.
- Fault 7: mutant (7.patch), subtest a_wrong_session.
- Fault 8: mutant (8.patch). The split named no test; TestAnUnreadAssignmentGoesOutDuringTheTurnAndDoesNotGoOutAgain requires that the notice carries no assignment text.
- Fault 9: mutant (9.patch), subtest a_wrong_secret: a caller with a stale secret (an earlier launch of the same claim, same session) is answered.
- Fault 10: mutant (10.patch). The daemon does not record the registered session on the launch, so the first turn never gets its task.
- Fault 11: mutant (11.patch). A notice that was sent goes out again each taskNoticeRetry while its task stays unread.
- Fault 12: same patch as fault 11 (11.patch). "Repeat a notice on a timer or after a turn" is one observation: TestAnUnreadAssignmentGoesOutDuringTheTurnAndDoesNotGoOutAgain counts every notice across ten minutes of the turn, the turn end and ten minutes after it ("the daemon sent %d notices while the assignment stayed unread across the turn end, want one"), so any second notice, by timer or after the turn, fails that one assertion. The notice code has no turn input, so no separate product change is possible for "after a turn".
- Fault 13: mutant (13.patch). A daemon with an empty notice table (as after a start) treats each open, unread launch as already told.
- Fault 14: mutant (14.patch). The notice goes out while the agent's declared wait stands.
# v-wake-first-start, faults 15-28: notes
These notes explain the choices for faults 15-28. Faults 1-14 and the main fault are in the `-a` files.
## Tests outside the map of the check (two rows each: treatment and control)
- Faults 26 and 27 use `TestAReplacementKeyCannotReadTheOriginalTaskTextFirst` (workflow package, `workflow_test_shard_1`). No test in the map of the check reads the task text with a changed worker key. This test proves the sentence "The new bound launch refuses the changed key with 403 and no task text".
- Fault 22 uses `TestAWorkerThatDoesNotStartTheTaskOfAMessageIsAskedOnce/it_does_nothing` (agentrun package, `agentrun_test`). No test in the map of the check restarts or counts the agent program after an unanswered notice. This test proves "No number of unanswered notices stops, restarts or delays the agent": the launcher asks once and then gives the next message as it is.
- The map of the check holds no treatment row for T1, T2, T4, T6, T10, T12 or T13. rows-b.tsv adds a treatment row for each test that it uses. The `-a` rows can hold the same treatment rows.
## Scope of single patches
- Patch 27 removes the key comparison in `AuthorizeTaskWorker` (packages/envoy/internal/dispatch/api/core/workflow_tasks.go). The GET route checks the key in two places: the handler `agentTask`, and `readLaunchTask` -> `authorizeCurrentTaskLaunch` -> `legionkit.AuthorizeTaskLaunchWorker`. Both use the shared function, so one product change removes "only the key comparison on GET".
- Patch 26 stores no worker key thumbprint when `ConfirmTaskLaunch` inserts a new launch (packages/envoy/internal/dispatch/workflowstore/task_launches.go). That is "omit the binding".
- Patch 24 adds an extra message after a taken notice stays unread for 15 minutes. T6 keeps the notice unread for 20 minutes across the end of a turn and wants one message.
- Patch 23 delays the notice that is due again (for example at the end of a pause) by 10 minutes after a taken, unread notice. T4 wants the fourth publication at the resume.
- Patch 22 ends the agent program (`runner.gone`) when the launcher has asked once about a waiting task and the agent has not answered.
## Faults 18 and 28 (same test, separate patches)
Both faults use T13, but they fail at different assertions, so each has its own patch:
- 18 (the read ignores the report on its way) fails at line 154, "the report of the first is on its way", with task zebra.
- 28 (read_at counts as proof of arrival) fails at line 152, "a repeat after a lost answer", with task ant.
## T3 is missing by name
`TestAWorkerRecoversATaskReadAndAReportWhoseRepliesWereLost` is not in the tree at 231843dbc895, in verification-v165.txt or in results.json. A `git log -S` search over all refs stopped at its 600-second limit. Fault 28 uses T13, because T13 line 152 proves "Dispatch returns the same text and first read time on retry".
## Fault 16: STAYS_GREEN
"Require permission from the daemon ... detect each extra call". `dispatch task start` asks the launcher only for `agent` (`queryAgentIdentity` in dispatch-launcher-task-start-command.ts). These task-start tests do not assert the kinds of launcher request or count them:
- dispatch-launcher-task-start*.test.ts
- dispatch-launcher-cli-start-task-read.test.ts
The `kinds).toEqual(["agent"])` assertions in dispatch-launcher-cli-credential.test.ts (lines 267 and 303) cover declare-wait only. The launcher socket in cli-start-task-read answers ok to any kind. No Go test of the daemon counts a permission call before the task read. So no mapped or other existing test detects an extra permission call. No test was written.
