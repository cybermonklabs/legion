# Early read of 5b1cf3d7a4f6c7d846ed346d35406fa327c0d305 (07:12Z, 2 January 2027)

Branch scratch/INFRA-10507-app-id, parent 4c1ec4f8. implementer-4 opens its pull request once #20257 is on `main`. Source reading only.

- No correctness finding. Both cases of PR comment 8301428924 are repaired: the publication takes `cmp.Or(e.GitHub.AppID(), s.Producer.DispatchApp)`, and the confirmation sets `app_id` where it is 0 and GitHub showed the row's own run.
- No production path writes 0 after it: the posting evaluator (startup_github_loops.go:181) has the same client and configured id as its loader, the other (:152) is ReadOnly, recoverLostCreates and CheckPublisher always have the id.
- Smaller finding, sent: the deleted test was the only window test that a recovered run gets the App's id.
- To see in its pull request: that test back, both new tests red at 4c1ec4f8, `ci`, mergewindow tests and go_vet_linux.

## Since then

- 5b5ab250bd1eb9507f3baa32f4eaec2e9a463208 adds TestARunFoundAfterALostAnswerHasItsApp alone. Read at 07:22Z, no finding.
- implementer-4's message of 07:44Z, runs not read by me yet: 20270102T071556Z-5b5ab250bd1e-60bc, 7 of 7 targets pass. Control 20270102T073233Z-eef58cb53b55-4769 (the tests on the code of 4c1ec4f8): TestARunHasTheAppThatTheSnapshotNames and TestAConfirmedRunOfTheReleaseBeforeGetsItsApp find App 0, and nothing else fails.
