# v-engine-session-machine notes

- Faults 1 and 2 share 1.patch: one mutant (spawn success stores the claim ready; the spawn row of the state table is widened so the machine's row check does not refuse first). One assertion proves both: a claim whose process has not connected reports running. Two rows, one per fault number, both name 1.patch.
- Faults 4 and 5: census control_case rows already exist (a_report, a_wait). No patch and no new rows. Both subtests run and pass: evidence/4-5-control_case.txt.
- Fault 3: 3.patch changes agentrun/journal NewRun to zero Retry.Failures only. Row on TestNewTriesKeepTheirCountAndTheirLongerWaitsAcrossRestartsAndAnAbsentDaemon.
- Fault 6: 6.patch makes agentrun's runner start the program once more after it ended by itself. Row on TestEndOfTheProgramEndsTheRunner (census treatment test), not on the list's T1, which runs no runner code.
- Fault 7: the new missing test (packages/daemon/internal/daemon/spent_worker_budget_test.go) and its patch are in ../missing-tests/. Its census name is faults/v-engine-session-machine/7.patch.
- TestTheRegistrationDeadlineRetiresALiveUnregisteredProcess also fails under 1.patch, but in its harness step ("state = ready, want launching"), so it has no row.
- Finding on the census row "none / removed; successor reversed": the successor
  TestARunOutWorkerTellsItsArchitectAndAFailingRootArchitectTellsTheControllerOnce
  (packages/daemon/internal/daemon/controller_topic_test.go) does assert the worker-died notice on the architect
  topic (lines 130-156) and the failed state with exhausted_at set (lines 158-167), not only setup lines. Under the
  missing-test patch it fails too, but only after a 5-minute testwait give-up
  ("gave up waiting for every notice row of the failure finished and its architect told"), so it is no good control
  row for fault 7; the new test fails at an assertion in 7 s.
