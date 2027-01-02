# v-defect-beside-run: fault controls

- 3: mutant 3.patch; the workflow read hides the issue's defect records while any launch of the issue has no end, which delays each defect until no task runs. `TestDefectsBesideARunHoldTheNextChangeUntilTheWaitingWorkIsDelivered` fails at "the failed report after the merge is not on the issue at the first read after it came" (defects []) while B runs.
- 1, 2, 4: the early starts of the next change (while B runs, and while W needs Y and Y waits) get a new test on branch infra-3570/tests-12; `TestDefectsBesideARunHoldTheNextChangeUntilTheWaitingWorkIsDelivered` has no subtests, so no existing case plants them.
