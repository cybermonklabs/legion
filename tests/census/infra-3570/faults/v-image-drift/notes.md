# v-image-drift notes (ImageDrift)

Approved words: /work/faults/checks/v-image-drift.json (sha256 3823c913...). The numbered list is a guess; the words decide. Product code of the runs: 231843dbc89 (same daemon product code as 17362dfaae2c; every patch applies there).

## Faults and how each is shown
- 1 mutant: a due update reads the pod workspace (a read that only logs) and still replaces. T2/published_work fails at the no-workspace-read trace.
- 2 mutant: the old hold is back on an eligible dirty pod, so the update never replaces it. T2/uncommitted_files times out waiting for the replacement.
- 3 mutant: the eviction omits the pod UID precondition, so a same-name successor is deleted. T6.
- 4 mutant: background work that a running report names no longer holds the round. T8 background subtest.
- 4.1 mutant (added: the words name the active turn beside the background hold; 4 shows only the background half): readRoundHolds drops the working claims. TestPodUpdateAsksNoRoleOverTenSweeps fails at "the pod was replaced 1 times, want none while the implementer's turn runs" (3 of 3 runs).
- 5 mutant: a started agent between turns or in a declared wait, task unfinished, no longer holds the round. T8 subtest whose Go name holds literal commas; the subtests column holds it exactly.
- 6 mutant: draining drift is treated as due, so a healthy pod turns over. T1.
- 7, 8 handed: controls built on branch infra-3570/kind-image-drift by another lane; the doc lines (running-legion.md 668 and 688-710) are outdated (no product gap).
- 9 mutant: a 403 on the eviction is treated as success. T3/the_same_UID.
- 9.1, 9.2 mutant (split: the words name a failed read and an absent pod separately): the same 9.patch, run on T3/a_failed_read and T3/no_pod one at a time, because the a_successor_UID case panics in its rig under the patch. One patch, three rows; the same assertion (evict_test.go:232) proves each.
- 10 mutant: a launcher's unsent turn end no longer holds the due pod (owesTurnEnd forced false).
- 10.1 mutant: the running-turn hold is removed; the patch touches two places (the working claims in readRoundHolds and the working state in turnOpen), because a converted run's turn is read in both.
- 10.2 mutant: the hold of a launcher whose state the daemon has not heard since its restart is removed; two places (the unread claims in readRoundHolds and the !stateTold term of turnOpen).
- 10.3 mutant: the hold of the task a converted worker began is removed (between turns).
- 10.4 mutant: a declared wait for checks no longer holds (boundWaiting keeps only own-job waits).
- 10.5 mutant: a declared wait for the worker's own job no longer holds (boundWaiting keeps only check waits).
- 10 to 10.5 are shown by the new test TestEachHoldOfAConvertedWorkerNamesItInTheRoundsReadingAfterTheOldGrace, one subtest per hold: each patch failed 3 of 3 runs, base passed 3 of 3. The branch's control of 10 on T7 is dropped (drop.ImageDrift.tsv): T7 checks for an eviction after one sweep, and the replacement's second read often finds another claim's machine in a decision, so it sees these faults only by chance (measured with 5 runs: 10 failed 0/5, 10.1 2/5, 10.3 12/20 subtests, 10.4 1/5, 10.5 2/5, 10.2 5/5). T7 keeps its treatment row: it passes and tests the approved holds end to end.
- 11 mutant: after a stop the runner is held back 25 s for report delivery. T5/while_the_agent_runs.
- 11.1 mutant (split: the words pair "insert a job scan" with "detect the extra read"): each pod update reconcile asks the runtime for the process of every claim. The new test TestAPodUpdateRoundSearchesForNoProcessOrJob counts FindTaskProcess calls over five sweeps and fails with 15 searches (3 of 3 runs).
- 12 mutant: a forbidden (403 RUN_REPORT_FORBIDDEN) answer is treated as unanswered. T9/no_right_to_the_launch.
- 12.1 mutant (split: the words name three files): UnsentReports drops its SavedAt-before-login test, so an earlier run's report after "not yet" holds the pod. agentrun A1/not_yet.
- 12.2 mutant (third file): an unreadable report file is counted as unsent. agentrun A2.
- 13 mutant: an unsent launcher report no longer holds the pod (writer clears first). T4/writer_clears_first.
- 13.1 mutant (split: the words say either order): the writer hold is ignored, the same diff as 4.patch in its own file because its Expect differs. T4/report_clears_first.

## New tests (test files only, no product change; each under 5 s)
- newtests/packages/daemon/internal/daemon/zero_early_evictions_test.go: TestEachHoldOfAConvertedWorkerNamesItInTheRoundsReadingAfterTheOldGrace (faults 10 to 10.5). It reuses the T7 setup and asserts the round's own reading of holds after the grace, which does not depend on another claim's transient state.
- newtests/packages/daemon/internal/daemon/zero_process_searches_test.go: TestAPodUpdateRoundSearchesForNoProcessOrJob (fault 11.1). It wraps the fake runtime and counts process searches.
- Both names start with zero_ so the files sort last in the package and the shard order of existing tests does not change.
- Both new tests pass under -race, 2 runs each (logs/v-image-drift/NEW.race.base.log), as the Bazel target runs them with race on.

## Rows
- Targets: the branch's per-check labels (daemon_test_shard_110, sandbox_test_shard_2, agentrun_test_shard_1, launcher_test_shard_1). wrapper.sh does not shard when the caller selects tests by name, so any shard runs the named test; check_targets.py accepts that.
- Treatment rows added beyond the check's TSV: T7, T5, T9, T4 (first hand-in), A1, A2 and the two new tests.
- drop.ImageDrift.tsv: the branch row of fault 10's control on T7, to remove.

## Struck / merged / twin
- None struck, none merged. No v-image-drift-combined check exists, so there are no twin rows.
- `none` row `TestPodUpdateAReportWithNoFinalAnswerHoldsItsRunUntilTheEndOfItsTurn`: commit 85d9c8578de0 ("the launcher sends a saved report to Dispatch itself") removed it, with two subtests of `TestPodUpdateHoldsOfEachClaimOfTheRound` about undelivered reports. The old test held `runs.owesTurnEnd` until `agents.Ended`; after that commit the launcher, not the daemon, sends the saved report, so the hold is read from the launcher's unsent reports.
- Successor: `TestAPodUpdateWaitsUntilTheReportOfADeadAgentReachedDispatch` in `packages/daemon/internal/daemon/podupdate_dead_agent_report_test.go` (line 117), subtests pending, absent, unreadable and "from an earlier run". It carries the sentence [words: text, sentence 4] for the report case: lines 165-169 hold the clock past `podUpdateBound` and require no replacement while Dispatch has not received the dead agent's saved report ("the pod was replaced %d times past the bound, and Dispatch did not have the report on its disk"); lines 171-178 release Dispatch's answer and require exactly one replacement. Lines 155-160 are the contrast: with no report waiting (absent, unreadable, from an earlier run) the pod is replaced once. The row uses subtests `-`, so every subtest counts.
- The test is not in the map, so a treatment row is added with target `//packages/daemon/internal/daemon:daemon_test_shard_110`, the shard this check's other daemon rows use; no test_parts target names it, and the wrapper bypasses sharding when `-test.run` names the test.
- Related row already in the map: row 33, `TestAPodUpdateWaitsForBothThePluginWriterAndTheLaunchersReport`, covers an unsent launcher report holding the pod at the first transition; the ImageDrift notes (`tests/census/infra-3570/faults/v-image-drift/notes.md`, line 31) map the removed test's sentence to it. The row added here covers the other half, the report of an agent that is already dead, which that test does not reach.
- Pass log: `/work/faults/coverage/logs/v-image-drift.dead-agent-report.log` (PASS, all four subtests, 8.89 s for the package).
- Build cluster, Bazel: at 4a01e11a748f, daemon_test_shard_110 with -test.run naming the two new tests passed (all six hold subtests and the search count), run 20270102T072504Z-4a01e11a748f-a53d.
- Fault 6 row names the ten drift-kind subtests of TestADrainingDriftOpensNoRound: the parent has no assertion line of its own. Framed run with the program's filter read with go_cases: each subtest fails with the Expect line as its only message; base passes.
- Fault 12.3 (added; the daemon's filter of obsolete report refusals that PR #22945 adds): 12.3.patch drops the count decrement for a superseded launch and for a retired launch. It applies to the product of #22945 (head d990fa160181), not to this branch's product tree, and the test it names comes with #22945; the owner takes it with the replanted 12 and 13 when #22945 is on main. At d990fa160181, framed run read with go_cases: another_daemon_retires_the_launch, retirement_survives_a_daemon_restart and successor_binds each fail with the Expect line as their only message; binding_arrives_after_the_notice stays green; base green. At the same head the replanted 12 (launcher classification) is red on no_right_to_the_launch, 13 on writer_clears_first; 12.1, 12.2, 13.1 and 4 apply unchanged and stay red at their cases.
