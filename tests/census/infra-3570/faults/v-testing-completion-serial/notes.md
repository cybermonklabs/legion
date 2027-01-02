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

## Joined scenario test B (daemon restart)

### Test

`packages/daemon/internal/daemon/testing_serial_dispatch_test.go`, `TestTestingSerialDaemonTellsTheLiveArchitectOnceAndReturnsTheWorkOnceAcrossARestart`, target `//packages/daemon/internal/daemon:daemon_test_shard_1` (any shard runs a test selected by name).

It runs on the real daemon, the scratch Dispatch binary, a real Envoy listener and the controlled runtime (`newAttestationRigOn`). One issue carries a plan of `work` (implementer) and `test` (tester bound to the joined pull request, attesting `work`). The story is the same as in A: one tester session, its immediate receipt, one notice at ten minutes, a late failure that returns the work once, and replays that change nothing.

### How the daemon rig reaches the words

- Ten minutes without a clock: the test moves the report's stored received time back eleven minutes, then restarts Dispatch. The notice job's first pass at start finds the report due. A proves the exact boundary (a second before ten minutes, and ten minutes).
- The real architect inbox. Two settings are needed for Dispatch's send to reach Envoy:
  - The listener knows Dispatch's principal. A local OIDC issuer signs one token for Dispatch (`ENVOY_ACCOUNT_TOKEN_FILE`) and one for the daemon and the test (the daemon's `EnvoyTokenFile`, the listener's bearer). The listener has `ENVOY_DISPATCH_PRINCIPAL`.
  - The architect session registers with the `aside` delivery mode, the mode of the notice's mention.

  Without the principal, the intent fails with "source is taken from Dispatch's own principal alone". Without `aside`, it fails with "does not advertise aside". Both refusals are right, so neither is a find.

  The test reads the architect's copies from the ENVOY_NOTIFICATIONS stream on the architect's agent subject. That stream is Envoy's stored inbox for the session.
- Actual successor starts: the implementer's process is ended after its report (as the existing attestation test ends a process before it counts a relaunch). The fixer then needs a new runtime start. A live process would take the fixer as a resume, with no start.
- Restart of the live daemon: `restartAttestation` restarts the daemon that owns the returned attempt, and then Dispatch restarts too.

### Words part -> assertion (B)

| part | assertion |
|---|---|
| immediate receipt, task in testing, no notice before ten minutes | the accepted receipt of the tester's attempt; `testingSerialDaemonInTesting`; Dispatch holds 0 notice intents |
| one notice at ten minutes to the live architect, decides nothing | one notice intent recorded; exactly one copy in the architect's Envoy inbox, naming task, attempt, revision and check; the architect reads it as its own message (`GET /api/v2/messages/<id>`, target `session:<architect>`); the task stays in testing |
| no repeat after a restart, and a retry before the return answers the original receipt | the notice's stored time moves back eleven minutes and Dispatch restarts; a replay of the waiting report answers its receipt; for 3 s the notice count stays 1; the inbox holds one copy; the task stays in testing |
| late failure returns the work once, with actual starts | the decision is fail at the failing check's serial; the successor has the previous attempt and the receipt as a finding, and one recorded launch; controlled-runtime implementer starts are +1; the fixer runs on a newer process generation |
| live daemon restart and replays add nothing | after `restartAttestation`, a Dispatch restart and two replays that answer the original receipt: for 3 s, implementer and tester starts are unchanged and the notice count stays 1; the inbox still holds one copy; report, round, attempt and launch counts are unchanged; the work slot keeps the one successor |

### Controls on B (census patches)

| patch | fault (short) | red at |
|---|---|---|
| 7 | a restarted notice pass sends again | B:156, "a restarted process's pass sent 1 notices (<nil>), want none" |

Patches 13 and 14, a refused retry before and after the return, left B green on the build cluster (runs below), so B has no rows for them. The daemon sends every replay under the same forward report key (`packages/daemon/internal/dispatch/report.go:97-99`, `ForwardReportKey`), and Dispatch answers a replay under that key before the submission match that those patches change. A catches both with a new request key (A:187, A:232).

No census patch makes a second successor start or loses the return. None is planted for that, because on this live-restart path the boot does not start a live claim again. The daemon restores each stored claim (`packages/daemon/internal/daemon/daemon_supervision.go:461`). It queues a claim for relaunch only in two cases. The first is an unfinished launch (`supervisor.go:347` and `supervisor.go:369`): a live state with no recorded process (`packages/daemon/internal/supervise/machine.go:1906-1907`). The second is a claim whose process the previous daemon charged dead (`boot_relaunch.go:481-490`). The successor's claim has a recorded, running process, so the restarted daemon keeps it as it is, and the worker reconnects to it. Two faults forced each of those decisions for every live claim. Both left B green, with no Spawn or Resume in the controlled runtime. So a later guard also stops the relaunch; I did not trace which one. Neither fault is a valid control, and neither is kept.

### Evidence

Build cluster, target `daemon_test_shard_1`, Bazel with -race, the current B file:

| ref | build run | artifacts sha256 | result |
|---|---|---|---|
| base (check-cases) | 20270102T134143Z-4d32c3c032f3-a399 | c69d9a154e873b5706e2fce45377faf2eea767a096ceccb5447b9e867e9e5ff9 | PASSED in 32.8 s |
| main (origin/main) | 20270102T134146Z-fc7407fe584c-f4ff | 74ce2c43ad825f1ed81f96fcae32a71edaee49c81c35772d964128ea7dff8729 | PASSED in 37.4 s |
| 7 | 20270102T134144Z-ab1ce7179145-faed | 143b4ddb32c9370abaa5b3af3d13b7d6b0dc30f5d8b0c06d29a76f28fc050794 | FAILED, expect-match at B:156 |
| 13 | 20270102T134144Z-469c27bb3783-9067 | 1918539c03d9d26c92fd0505df9dcf494c9bfc5c68d998f0cd947f58383cf28d | PASSED (no control on B) |
| 14 | 20270102T134144Z-a255ce2ba2f3-53f3 | 725abe8c97fc232742b56418e9acb20d1eb9c1701015d3fa7b295516cc900a14 | PASSED (no control on B) |

B adds no new patches.

### Finds

No product gap.
