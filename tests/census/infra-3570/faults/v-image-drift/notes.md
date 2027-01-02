# v-image-drift notes (ImageDrift)

Approved words: /work/faults/checks/v-image-drift.json (version 164, sha256 3823c913...). The numbered list in list.txt is a guess; the words decide.

## Faults the words require, and how each is shown
- 1 mutant: a due update reads the pod workspace (a read that only logs) then still replaces. Shown by T2 (TestADueUpdateEvictsAPublishedADirtyAndAnUnpushedPodAlikeAndReadsNone/published_work): the trace fails (wantNoWorkspaceRead) even though the pod is replaced.
- 2 mutant: the old hold is back on an eligible dirty pod; the update fails to replace it. T2/uncommitted_files times out waiting for the replacement.
- 3 mutant: the eviction omits the pod UID precondition, so a same-name successor is deleted. T6 (TestAnEvictionWhoseUIDNoLongerMatchesLeavesTheSuccessor).
- 4 mutant: background work a running report names no longer holds the round (a live writer loses its pod). T8 subtest "background work that a report from before the last turn names still holds the round".
- 5 mutant: a started agent between turns or in a declared wait, task unfinished, no longer holds the round. T8 subtest "an agent between turns or in a declared wait, ...". NOTE: this Go subtest name contains literal commas; the rows subtests column holds the exact name with its commas.
- 6 mutant: ordinary nonbreaking (draining) drift treated as due, so a healthy pod turns over. T1 (TestADrainingDriftOpensNoRound) — all draining kinds replaced.
- 9 mutant: a 403 on the eviction treated as success (false replacement when the original UID stands or the read fails). T3/the_same_UID. Ran only the the_same_UID subtest: the fault also makes the a_successor_UID subtest's rig panic (the mutant suspends/deletes the pod the successor reactor then dereferences), so the clean assertion is captured on the the_same_UID subtest alone.
- 10 mutant: a converted worker whose launcher holds back an unsent turn end no longer holds the due pod (early eviction). T7 (TestConvertedWorkerHoldsTheDuePodUntilItsOwnHoldEnds)/unsent_turn_end_ends_by_launcher_state. owesTurnEnd forced false.
- 11 mutant: after a stop, the runner is held back (25s) for report delivery when a report has no answer — the order to end the agent is delayed. T5 (TestAStopDoesNotWaitForTheAnswerToAReport), agentrun. A finite 25s hold, not an unbounded one, so the named case fails by its assertion without a synctest deadlock.
- 12 mutant: a forbidden (403 RUN_REPORT_FORBIDDEN) report answer is treated as unanswered, so the obsolete report keeps the pod and the next start waits. T9 (TestWhatAnAnswerMeansForTheReportAndForTheNextStart)/no_right_to_the_launch, launcher.
- 13 mutant: an unsent launcher report no longer holds the pod, so a due update evicts on the first transition while the report is in flight. T4 (TestAPodUpdateWaitsForBothThePluginWriterAndTheLaunchersReport)/writer_clears_first.

## Faults with no replayable Go mutant (server-side, e2e only) -> open
- 7 open: "Bypass the daemon's target check ... Fail if Kubernetes permits the foreign worker, unknown ownership, absent target or missing, wrong or stale UID." The refusal is the namespace/project ValidatingAdmissionPolicy enforced by the Kubernetes API server (docs running-legion.md "An identity for the daemon"; live e2e scripts/e2e/issue-create-production-kind.sh). No Go unit test exercises the policy, and the daemon does not enforce it, so no replayable daemon patch expresses it. The daemon-side "bypass the target check" (omit the UID precondition) is demonstrated by 3.patch and caught by T6.
- 8 open: "Remove server enforcement in a separate isolated control." Same: the ValidatingAdmissionPolicy is Kubernetes YAML, not repository Go; no Go unit test / no replayable daemon patch.

## Tests added beyond the check's TSV (treatment + control rows, per the lead's rule)
Not in the shipped v-image-drift.tsv, so each got a treatment row (role treatment, fault_id -, patch -), run once unpatched (base log kept), plus its control row:
- T7 TestConvertedWorkerHoldsTheDuePodUntilItsOwnHoldEnds (fault 10) — base in daemon.base.log.
- T5 TestAStopDoesNotWaitForTheAnswerToAReport (fault 11) — base in T5.base.log.
- T9 TestWhatAnAnswerMeansForTheReportAndForTheNextStart (fault 12) — base in T9.base.log.
- T4 TestAPodUpdateWaitsForBothThePluginWriterAndTheLaunchersReport (fault 13) — base in daemon.base.log.

## "removed from the sources" treatment rows in the shipped TSV
- TestPodUpdateBackgroundNoReportAtAllHoldsTheRound: the sentence "background work holds the round" is proven by the live TestPodUpdateHoldsOfEachClaimOfTheRound (T8), already a treatment row in the TSV; no new successor row needed.
- TestPodUpdateAReportWithNoFinalAnswerHoldsItsRunUntilTheEndOfItsTurn: the sentence "an unsent report holds the pod until its run ends" is proven by the added treatment row for T4 (TestAPodUpdateWaitsForBothThePluginWriterAndTheLaunchersReport).

## Targets
- daemon tests: //packages/daemon/internal/daemon:daemon_test_shard_110 (reused from the TSV; the go_test wrapper bypasses sharding when -test.run names the test, so any shard runs it).
- sandbox tests: //packages/daemon/internal/runtime/sandbox:sandbox_test.
- agentrun: //packages/daemon/internal/agentrun:agentrun_test_shard_1 (shards=8; any shard runs the named test).
- launcher: //packages/daemon/internal/launcher:launcher_test_shard_1 (shards=8; any shard runs the named test).

## Struck / merged
- None struck. No fault number merged into another.

## No twin
- No v-image-drift-combined check exists (checks/ has no such file), so no twin rows.

## Open: controls the words require separately that this hand-in does not yet show
- 10: the words say "Remove each converted hold separately". T7 has one case per hold. Only the unanswered-report (unsent turn end) hold is shown, by 10.patch. Still open: running turn, between turns, wait for checks, wait for own job, unknown launcher state after a restart. Each needs its own mutant; the places are readRoundHolds (working, unread), taskwayRuns.unfinishedTask (started launch) and taskEnds.boundWaiting (checks vs ownJob). The base for every T7 case is already in daemon.base.log.
- 11: the words pair "insert a job scan" with "detect the extra read". No daemon test counts a job or process search, so this half is probably STAYS_GREEN, but no mutant was run. 11.patch shows only the late-stop half.
- 12: the words name three files. 12.patch shows only the file whose sender lost authority. Still open: the earlier run's report after "not yet" (agentrun TestAReportOfAnEarlierRunIsNotSentAndStaysForTheNextStart/not_yet, unsent_test.go:276) and the unreadable file (agentrun TestTheReportsWithoutAnAnswerAreCounted, unsent_test.go:37). Both need a mutant in agentrun.UnsentReports (saved.go:78-98) and a treatment row.
- 13: the words say "in either order". 13.patch shows only the writer-first order. The report-first order needs the writer hold ignored. That is the same product change as 4.patch, so it needs its own patch file, because 4.patch's Expect does not match the T4 assertion.
- 9: the words also name "the read fails". 9.patch ran only on the_same_UID. The a_successor_UID case panics under the patch (a rig nil dereference), so the a_failed_read case still has to be run on its own.
- 7 and 8: the server enforcement is the ValidatingAdmissionPolicy YAML in running-legion.md. No Go test and no e2e script installs it, and the two live tests (live_pod_update_test.go, live_install_test.go) never send an unauthorized eviction. No replayable patch can show either fault. A live test against a kind cluster with the policy installed would be needed. Question for the check owner: is a kind-cluster admission test in scope before merge?
- The check file on disk is version 164 (sha256 3823c913...). The lead referred to v165, so the parent should confirm that the sha256 in the rows is current.
