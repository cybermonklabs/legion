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
