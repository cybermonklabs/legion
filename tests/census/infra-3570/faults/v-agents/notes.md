1 mutant: 1.patch and 2.patch both fail the first hold assertion of TestTwoChecksOfOneKeyTakeTurnsOnItsOneSessionAtOneRevision; each Expect tells them apart by the claim that took the review (an agent of its own for 1, the key's own worker for 2).
3 other_test: TestDefaultTestAndReviewRunTogetherOnTwoAgentsAtOneRevision proves "Two distinct agents can work in the issue's shared directory at once."; the listed TestANeverPlacedSessionMatchesOnlyItsIssueWorkspace tests only a placement match and stays green under 3.patch.
4 split: "the dead or incompatible session" names two faults of two runs: 4.1 the lost (dead) keyed session stays D's assignee; 4.2 a session of another model stays D's assignee.
4.1 added: shown by TestALostKeyedSessionStartsTheNextTaskFreshAndTellsTheArchitectOnce, whose launch of the next task fails on the kept dead session.
4.2 added: shown by TestTypedTaskLaunchDoesNotBindAnIncompatibleReadyWorker/different_model_needs_a_fresh_process.
