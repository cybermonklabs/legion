# v-engine-session-machine notes

- Faults 1 and 2 share 1.patch: one mutant (spawn success stores the claim ready; the spawn row of the state table is widened so the machine's row check does not refuse first). One assertion proves both: a claim whose process has not connected reports running. Two rows, one per fault number, both name 1.patch.
- Faults 4 and 5: census control_case rows already exist (a_report, a_wait). No patch and no new rows. Both subtests run and pass: evidence/4-5-control_case.txt.
- Fault 3: 3.patch changes agentrun/journal NewRun to zero Retry.Failures only. Row on TestNewTriesKeepTheirCountAndTheirLongerWaitsAcrossRestartsAndAnAbsentDaemon.
- Fault 6: 6.patch makes agentrun's runner start the program once more after it ended by itself. Row on TestEndOfTheProgramEndsTheRunner (census treatment test), not on the list's T1, which runs no runner code.
- Fault 7: the new test TestASpentWorkerLaunchBudgetEndsTheWorkerExhaustedAndObligesItsArchitect (packages/daemon/internal/daemon/spent_worker_budget_test.go) is on branch infra-3570/tests-11, not on main; its rows replay once that branch joins this map's branch. 7.patch makes the workflow give no worker-died notice when the worker's launch budget is spent (workflow/engine_claim_failure.go). It applies at this map's base and at main 1203e4f1f0f; the test passes without it and fails with it at the notice-rows assertion at both.
- TestTheRegistrationDeadlineRetiresALiveUnregisteredProcess also fails under 1.patch, but in its harness step ("state = ready, want launching"), so it has no row.
- The two map rows with runner none for removed tests are gone: TestAnArchitectsIssueIsToldEachTimeItsFailedLaunchesReachTheLimit has its current form in TestEachCrossingOfAnArchitectsFailedLaunchesQueuesItsOwnNotice (a treatment row of this map), and the worker half of TestARunOutWorkerTellsItsArchitectOnceAndAFailingRootArchitectTellsTheControllerNothing is proved by TestASpentWorkerLaunchBudgetEndsTheWorkerExhaustedAndObligesItsArchitect (fault 7). Its root-architect half was reversed on main (the root architect now tells the controller once), so no test takes that half.
- Finding on the census row "none / removed; successor reversed": the successor
  TestARunOutWorkerTellsItsArchitectAndAFailingRootArchitectTellsTheControllerOnce
  (packages/daemon/internal/daemon/controller_topic_test.go) does assert the worker-died notice on the architect
  topic (lines 130-156) and the failed state with exhausted_at set (lines 158-167), not only setup lines. Under the
  missing-test patch it fails too, but only after a 5-minute testwait give-up
  ("gave up waiting for every notice row of the failure finished and its architect told"), so it is no good control
  row for fault 7; the new test fails at an assertion in 7 s.
