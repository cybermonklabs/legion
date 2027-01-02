# v-testing-completion-serial: fault notes

- 6 is the fault of the check's main sentence (one notice at ten minutes): the pass finds the report owed a notice and never writes it; TestATesterReportStillWaitingAtTenMinutesTellsTheArchitectOnce fails at the count of the two processes' passes. No second patch for a worker that never starts the job: the same omission is already caught.
- 2 merged into 1: both faults show as a blocked live tester report, and one assertion catches both (the report submission in TestTaskTesterFailureAfterReportOpensOneFailureRound must answer 200 with an accepted receipt). A mutant that refused a report whose handoff names no check_states_serial was seen failing at that same assertion (status 400); only patch 1 is kept.
- 10 and 12 merged into 11: TestTaskTesterUsesCheckStatesOnTheTestedHead wants the stored serial to equal exactly the deciding serial 2. Patch 11 stores a stale serial (1). Mutants that stored a missing serial (0) or a later serial (3) were each seen failing at that same assertion; only patch 11 is kept.
- 4: after the return, the restored pass evidence gives the outcome "stale", not "pass", because the tested input is no longer current; the assertion still sees the failed decision replaced, so Expect accepts either word.
- 7 uses TestATesterReportStillWaitingAtTenMinutesTellsTheArchitectOnce, not the stop-and-resume test: that test runs a single notice pass, so it cannot see a repeat; the ten-minute test runs a restarted process's pass and wants no notice from it.
- 13 uses TestATesterReportStillWaitingAtTenMinutesTellsTheArchitectOnce (its retried report comes before any return) and 14 uses TestTaskTesterOpenPassTakesTheNewerFailureOnce (its replays come after the failure returned the work). The historical-report test has no replay. A second standing report for one run is impossible (unique index), so the dropped deduplication shows as a replay refused 409 rather than a second receipt.
- 15 uses TestTaskTesterHistoricalReportDoesNotSettleAnotherReportAtTheSameHead: with the commit alone as the key, the second attempt's report at the same commit is answered the first attempt's receipt.

## Joined scenario test

## Tests

- A (Dispatch, the notice clock): `packages/envoy/internal/dispatch/api/tests/workflow/workflow_task_tester_serial_story_test.go`, `TestTestingSerialOneTesterFromAHeldSettlementToAFreshAttemptAtTheSameCommit`. It uses real Dispatch server code over PostgreSQL (`testserver.NewTaskSettlementFixture`). It runs the notice passes at exact times through `api.NoticeTesterWaitsForTest`. A restart is a pass of a second process with its own pool (`storetest.SecondProcess`). One issue, one tester session and one plan (work, test, next) carry the whole story. It takes 8-10 s locally without -race.
- Why the controlled runtime is absent from A: the only clock hook for the notice job (`NoticeTesterWaitsForTest`, `api/task_tester_wait_notices_testhooks.go:14`) is internal to the envoy module. The `cmd/dispatch` binary reads the wall clock (`api/task_tester_wait_notices.go:79-95`). So the exact ten-minute boundary can be proved only beside Dispatch's code.

## Words part and sentence -> assertion (A, file lines)

| part, sentence | assertion |
|---|---|
| immediate receipt while the settlement is held, no handoff serial | A:105 (accepted receipt of the bound attempt), A:109 (basis still owed), A:114 (handoff stores no serial), A:118 (the tester reads its exact receipt) |
| nothing before ten minutes | A:140 |
| one notice at ten minutes, two processes | A:165, A:169 (one delivery to the architect session, keyed to the receipt), A:173 (names task, attempt, receipt, revision, check), A:177 (the architect reads it as itself) |
| the notice decides nothing; the task stays in testing | A:179 (waiting at a positive cursor), `testingSerialRequireInTesting` after each step |
| no repeat after a restart or a retry | A:183 (restarted process), A:188 (same and new request key before the return) |
| late resolution, exact serial | A:207 (fail at the tested head through the deciding serial), A:212 (one round, dependent held) |
| keys before and after the return; no repeated work | A:220, A:233 (same and new key), A:237 (restarted pass), `testingSerialRequireCounts` (receipts, rounds, attempts, launches, notices unchanged) |
| fresh attempt at the same commit: its own receipt | A:261 |
| early resolution: no notice | A:277 |
| open pass at serial S, then the newer failure once | A:285, A:296 (fail at S+1), one more round |
| replay of S (stored event and evidence again) | A:304-305 (stored event of S re-delivered), A:313 (S's evidence published again) |
| independent failure of the fresh attempt | A:331, A:338, A:340 (first attempt's receipt unchanged) |

Serials seen locally: 1 (held), 1 after release, 2 (first failure), 3 (fresh undecided), 4 (S, pass), 5 (failure), 6 (S's evidence again).

## Controls (A; local screen, each red at its Expect)

| patch | red at |
|---|---|
| 1 | A:103 status 503 CHECK_STATES_UNSETTLED |
| 2 (new: refuse a handoff with no check-state serial) | A:103 status 400 names the missing serial |
| 3 | A:296 (pass at 4, want fail at 5) |
| 4 | A:313 (pass at 6, want fail at 5) |
| 5 | A:140 |
| 6 | A:165 (0 notices) |
| 7 | A:183 (1 notice, nil error) |
| 8 | A:277 (10m0s, 1 notice) |
| 9 | A:179 (pass at cursor 1) |
| 10 (new: no serial stored) | A:207 (CheckSerial:0) |
| 11 | A:207 (CheckSerial:1) |
| 12 (new: serial one later) | A:207 (CheckSerial:3) |
| 13 | A:188 (409 before the return) |
| 14 | A:233 (409 after the return) |
| 15 | A:261 (answered the first attempt's receipt) |

## Finds

- No product gap. Every behaviour that the reader list asks for exists on check-cases.
- A test constraint, not a gap: a tester bound to a pull request can launch only at the commit that its attested input reported on that pull request (`workflowstore/task_launch_rules.go:182-201`). So in A the implementer works off the pull request, and only the tester's reports name the pull request's head.

## Build-cluster result (A)

- The base (check-cases + file) and origin/main (+ file) refs both passed: `workflow_test_shard_1 PASSED in 13.7s` and `in 12.1s`, under Bazel with -race.
- All 15 patch refs failed, and `gocases.py` reads `expect-match` for each one at the line in the controls table. None crashed or timed out.
