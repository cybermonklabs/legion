# v-partial-work-claim: fault notes

The patches live here once; the rows in v-partial-work-claim.tsv and v-partial-work-claim-combined.tsv name them.

- 1 (task claims issue-wide): 1.patch fails the_contributor_queued_first only, where the contributor holds the raced task and the source team's take of the unrelated task is refused; in the other case the source team holds both tasks.
- 2 (both competing execution requests accepted): 2.patch fails both cases of the race at the single-execution assertion.
- 3 (completion without its current claim): the guessed test TestOutsideTaskTakeBindsExecutingTeamAndReleasesOnlyItsAttempt has no completion step and stays green with 3.patch. TestOutsideTaskReportUsesOriginalAttemptAfterSourceParks/revoked_team catches it (the released worker's report is accepted). That test was a treatment only of the -combined map; it is now also a treatment row of v-partial-work-claim.tsv.
- 4 (parent approval instead of the pending source approval): no Dispatch test plants a source whose parent is the contributor's approved issue; TestTaskTakeAndConfirmRequireCurrentSourceApproval stays green with 4.patch. The parent-approval row of TestComposedWorkflowsLive/subset catches it. That test was a treatment only of the non-combined map; it is now also a treatment row of v-partial-work-claim-combined.tsv.
- 5 (source execution-access check bypassed): TestTaskTakeAndConfirmRequireCurrentSourceApproval has no denied-access row and stays green with 5.patch; the denied-access row of TestOutsideTaskTakeBindsExecutingTeamAndReleasesOnlyItsAttempt (a take naming another repository) catches it.
- 6 (take counted as source admission): TestOutsideTaskTakeBindsExecutingTeamAndReleasesOnlyItsAttempt asserts nothing about the source's status and stays green with 6.patch. TestComposedWorkflowsLive/subset catches it at its status assertion (the backlogged source reads in_progress after the take). TestOutsideTakesOfChildWorkGrantOneTeamAndKeepItsProjectAndParent and TestUnplannedIssueOffersOneStablePlanTask also fail with 6.patch; they are not added as rows.
- 7 (author's pass counted as independent): 7.patch fails the merge-evidence assertion of TestAnAdoptedImplementationNeedsAnIndependentPassAtItsRevision.
- Each fault has its own patch; no patch is shared.

# v-partial-work-claim: joined story (PartialScenario)

Test: `TestComposedOutsideTaskClaimLive` in `packages/daemon/internal/daemon/composed_workflows_outside_claim_live_test.go`.
Target: `//packages/daemon/internal/daemon:composed_outside_claim_test` (composed part, case `outside-claim`, deadline 60 s).
Helpers: `composed_task_race_live_test.go` (new) and `composed_workflows_worker_live_test.go` (small additions).
The `subset` case and its rows do not change. The twin `v-partial-work-claim-combined` has the same rows with its own sha256.

Story commit: `bb2bbc6d7e75` on top of origin/main `8cb167e785c5`. `tests.patch` is that diff.

## Items (MISSING list) and where the story covers them

1. `teams-in-two-projects-share-no-parent`: two daemons, two projects, no common parent. The source has a plan holder, plan one and a running `unrelated` worker.
2. `raced-take-grants-one-team-one-attempt` and `source-worker-and-manager-keep-their-claims`: the consumer plan waits on the source's exact `contribution` task. The contributor's take and the source team's own scheduling request queue behind the issue's owner lock. One grant, one attempt, one execution (by the contributor). The same `unrelated` attempt and process start ticks, the same plan holder and plan. The source manager schedules `remaining` under its own run.
3. `report-without-the-current-claim-is-refused`: a team whose plan custody was released reports: 409 `RUN_REPORT_CONFLICT`, no stored report, nothing on its attempt. The authorized report then completes.
4. `contributor-cannot-replace-the-source-plan`: 403 or 409. The same plan, the same execution grant, `remaining` open.
5. `backlog-source-task-starts-without-source-admission`: actual start through the daemon route. Status and parent unchanged. The home daemon's admission read (active, waiting, tree, team run, plan holder, admitted count, the issue's slot or slot reservation, slot count) does not change for 3 s. No source agent, no architect turn.
6. `child-rows-wait-for-their-own-conditions` and `only-the-authorized-child-runs`: two children of the contributor's approved issue; one with its scope pending, one approved but taken without repository access. Neither starts (the part waits up to 10 s for an actual launch or a held attempt). The pending child is then approved, and only it runs.
7. `original-result-reaches-the-dependent`: Dispatch keeps the original attempt's team, run, receipt, session, launch and revision, and the attestation of that attempt at that revision. The dependent's input is that original result.
8. `author-pass-does-not-open-the-merge` and `independent-pass-opens-the-merge-at-the-same-revision`: the merge route is the daemon's generated merger duty on the reported pull request. The author's pass (the author's agent key, a new session, through the take, launch and report routes) is recorded and stands, but no merger opens in 3 s and the pass does not count as independent. A source tester's pass at the same revision counts as independent, a `generated/merger/` attempt opens with the author's, the independent and the original attempts as inputs, and its launch is on the same pull request and revision. The pull request then lands and the merger reports the merge.
9. Fault 1.2 (issue-wide claims): red at item 2.
10. Fault 2 (both executions accepted): red at item 2.
11. Fault 3.1 (completion without the current claim): red at item 3.
12. Fault 4.1 (parent approval instead of pending source approval): red at item 6, on the actual launch.
13. Fault 5.1 (execution access bypassed): red at item 6, on the held attempt.
14. Fault 6 (the take admits the source): red at item 5 on the status read. Fault 6.1 (the source daemon records the backlogged source and gives it a slot when an outside team holds its task): red at item 5 on the admission read (`slot:false` before, `slot:true` after).
15. Fault 7.1 (session-only author compare): red at item 8: the merger opens on the author's pass alone.

## Fault runs (story commit plus the patch, all in one batch with a green baseline)

| id | failing part | failing line |
|----|----|----|
| 1.2 | raced-take-grants-one-team-one-attempt | `:166` the contributor's take, queued first, lost the original task to the source team |
| 2 | raced-take-grants-one-team-one-attempt | `:164` both the contributor and the source team took the task |
| 3.1 | report-without-the-current-claim-is-refused | `:243` the report of a team that released its plan custody was accepted |
| 4.1 | child-rows-wait-for-their-own-conditions | `:350` pending-child-before-approval: the contributor's task on ... started before its own conditions held |
| 5.1 | child-rows-wait-for-their-own-conditions | `:351` denied-child-without-access: the contributor holds ...'s task as attempt ... |
| 6 | backlog-source-task-starts-without-source-admission | `:295` the take changed the original issue's status or parent: ... Status:backlog ... Status:in_progress |
| 6.1 | backlog-source-task-starts-without-source-admission | `:308` the take gave the backlogged source an admission: before map[... slot:false slots:1 ...], after map[... slot:true slots:2 ...] |
| 7.1 | author-pass-does-not-open-the-merge | `:404` the merge route opened on the author's own pass at ... alone |

Not controls:
- `not-controls/1.1.patch` (a take clears other team runs' holds): red, but at the top-level wait for the contributor's worker (`:187`, timed out), before any part. It is not at an assertion.

Why the first 6.1 stayed green: it reached the path. The home daemon's intake worker reconciled the backlog source after the take and ran the mutant's insert, but `slots.issue` is a foreign key to the daemon's local `issues` table (`packages/daemon/internal/store/migrations/0004_record.up.sql:63-66`), and the daemon has no local record of an unlabeled backlog issue. The insert failed with `slots_issue_fkey` and the worker retried it four times (`logs/run-f6.1-testlogs`, daemon log in the run artifacts). The current 6.1 records the issue first and then takes the slot.

## Observations

- The daemon never starts a checker as the agent that wrote the work it checks (`packages/daemon/internal/daemon/task_launch.go:771-795`, `taskAgentKey`). So the author's pass reaches Dispatch only through the outside team's take, launch and report routes. The story stops both daemons around that step so that neither daemon launches its own tester for the check.
- The merge bot's failing list is stored nowhere a route can read. The story reads the merge route's answer as the generated merger duty instead.
