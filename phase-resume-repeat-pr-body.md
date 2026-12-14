## For the reviewer
**Review status:** The whole supervisor package passed with `-race` after the refusal fixtures were corrected. CI on this head and the affected-package suite remain open. Do not merge this head.


**Outcome sought:** A phase worker that completed its phase task and comes back on the same saved session is not given that task again.
**Why:** When a worker became ready with nothing pending, the daemon queued the phase's resume task again even after the worker had completed it. Every relaunch of the same session then received a duplicate prompt (INFRA-2811).
**Change:**
- When a phase prompt completes and the assignment and turn checks pass, the daemon records which session completed which issue run, phase, plan task and entry. It writes that record in the same database write that retires the delivery.
- When a worker becomes ready, and when the boot resumes a suspended owner, the daemon skips the automatic level-entry resume if that record matches the worker's current session.
- A worker that answers an update during its phase task, loses reported background work, or cannot prove that no background work was lost must receive that work again.
**Look at first:** `packages/daemon/internal/supervise/work_revision.go` and `packages/daemon/internal/store/phase_work.go` (revision transition and transactional certificate), `supervise/delivery.go` (retirement and matching), `workflow/catch_up.go` and `daemon/outbox.go` (resume decisions).
**Proven by:** Daemon tests run on the build farm against PostgreSQL and NATS with `-race`, at main and on branch snapshots. They include one test that starts the whole daemon.
**Size at `daf9fb07`, against main `f7705423`:** 70 files, +2,620/−395.

## The fix

- The `prompt_result` frame already carries an optional `status` (`completed`, `aborted`, `error`). The daemon's frame type dropped it. It now reaches the supervisor, and the Claude bridge sets it. A completion record requires `completed` and the other assignment and turn checks.
- Completion and revision columns are added to `claims`, and assignment identity, entry and revision columns to `pending_task_deliveries`. Every new column has a default, and no existing column changes meaning. Stop the daemon and run the way-back transactions in both migration headers, newest first, before rolling back: an older release cannot judge revision-bound evidence.
- A delivery counts as a phase assignment if it is a numbered phase start, a promoted worker's start, or a level-entry resume including silence repair. News, wakes, check looks, retro runs and explicit operator deliveries are not phase assignments. Level resumes carry their own text, without design news.
- A new phase assignment clears the completion record when it is queued. Update answers and lost background work invalidate completion; the bridge reports a late interrupted result as aborted.
- At boot, a resume of a suspended owner whose current session has a matching completion restores the process without a task. Registration then runs the ready rule again. If the stored session could not be resumed and a fresh session registered, that session gets the task.
- No timeout changes, no new transport, no ACP work.

## Work-revision invariant

The revision is per claim and is distinct from issue and launch generations. An eligible delivery and its completion certificate name the revision at which the work was assigned. A completion counts only for the same registered session, assignment and current nonzero revision.

An assignment-interrupting update answer, actual loss of background work, or an activity report that cannot prove no background work was lost advances the revision. A suspected death stays provisional until the process is let go. Disproof does not restore a certificate over a later invalidation. A completion recorded by an older release with no revision remains unknown and the task is recoverable.

Ordinary claim writes do not write the revision or completion fields. Explicit work operations advance the revision in the same transaction as the claim and any delivery they write, with an idempotent operation record shared by the production store and test store. Retirement omits a certificate that no longer matches the session, delivery or revision without refusing the delivery's retirement. Repair of an already-committed retirement preserves owed actions and writes later claim changes separately. After a refused write, an unrecorded work loss stays pending through the rebuild; the probe window paces its next write, except when a person or controller asks to end the claim.

An interrupted assignment that is later resent keeps its original revision. Its later result cannot certify the new revision, so the worker can receive one extra resume after it completes; the task remains recoverable.

The design follows the completion-record analysis: `dispatch://INFRA-2811/artifact/completion-record-analysis-md`.

## Before and after

Base: main `abc7d87cc989`. Every run below was a `scripts/e2e/daemon-go-job.sh` build Job in namespace `builds`, through the manager `theorem-multikueue`, with PostgreSQL, NATS and `-race`. The red and green Jobs read the raw `go test -json` logs (`step-N.log`); the green and mutation Jobs used #8807's runner at `80b9807c`, which reads those events itself.

### Red: the test changes alone on main (Job `daemon-go-vmpcz`, run `daemon-go-20261211T073241Z-abc7d87cc989-8a7beeb428d7421a`)

The same session, on main, receives the completed phase task again after every kind of comeback:

```text
--- FAIL: TestACompletedPhaseTaskIsNotRepeatedOnTheSameSession/an_operator's_suspend_and_resume (3.28s)
--- FAIL: TestACompletedPhaseTaskIsNotRepeatedOnTheSameSession/a_relaunch_after_a_death (0.69s)
--- FAIL: TestACompletedPhaseTaskIsNotRepeatedOnTheSameSession/a_resume_after_a_pod_replacement (0.44s)
--- FAIL: TestTheDaemonDoesNotRepeatACompletedTaskOnResume (164.11s)
--- PASS: TestAComeBackWithATaskStillPendingGivesNoSecondCopy (0.85s)
--- PASS: TestAProviderErrorKeepsAndRedeliversThePhaseTask (0.36s)
--- PASS: TestAnInterruptedPhaseTaskIsDeliveredAfterReplacement (0.38s)
--- PASS: TestAReplacementWithAMissingSessionReceivesThePhaseTask (0.45s)
--- PASS: TestAPromptThatRanNoTurnKeepsItsPhaseTask (3.24s)
```

In that run, the two boot tests and the newer-entry test failed for fixture reasons, not because of the defect: no admission slot, no numbered first entry, and a newer entry equal to the first. The fixture was corrected before the green run, which used the tests as committed here.

### Green at `a752a0ac`: the branch on main (Job `daemon-go-9q6ft`, run `daemon-go-20261211T082313Z-abc7d87cc989-e8378b6a25c16891`, patch sha256 `30f97c09…`, that tree minus the changelog fragment and one doc sentence)

```text
--- PASS: TestACompletedPhaseTaskIsNotRepeatedOnTheSameSession (3.92s)
--- PASS: TestAComeBackWithATaskStillPendingGivesNoSecondCopy (0.87s)
--- PASS: TestAReplacementWithAMissingSessionReceivesThePhaseTask (0.41s)
--- PASS: TestAnInterruptedPhaseTaskIsDeliveredAfterReplacement (0.32s)
--- PASS: TestAProviderErrorKeepsAndRedeliversThePhaseTask (3.03s)
--- PASS: TestANewerPhaseEntryIsDeliveredAfterACompletedTask (0.42s)
--- PASS: TestDaemonBootRestoresTheWorkerWithoutRepeatingItsCompletedTask (0.45s)
--- PASS: TestDaemonBootDeliversWorkWhenTheSavedSessionIsMissing (0.52s)
--- PASS: TestAPromptThatRanNoTurnKeepsItsPhaseTask (0.46s)
--- PASS: TestAnUnprovenResultDoesNotSuppressTheNextPhaseTask (4.03s)
--- PASS: TestTheDaemonDoesNotRepeatACompletedTaskOnResume (129.25s)
--- PASS: TestAnIdleIssuesPodIsReleasedWithItsClaimsKeepingTheirPhaseAndTask (0.34s)
ok  	github.com/sjawhar/legion/daemon/internal/daemon	130.752s
--- PASS: TestPromptResultRetainsItsCompletionStatus (0.00s)
--- PASS: TestAPromptResultDecodesTheBinarysOwnLineWhole (0.00s)
ok  	github.com/sjawhar/legion/daemon/internal/shimwire	1.060s
--- PASS: TestAPromptResultNamesTheDeliveryItsRequestIDCarries (0.01s)
--- PASS: TestATurnThatEndedInAProviderErrorStillReportsItsResult (0.01s)
--- PASS: TestAPromptResultCarriesItsCodeToTheSupervisor (0.00s)
ok  	github.com/sjawhar/legion/daemon/internal/stream	1.129s
--- PASS: TestTheGivenEntryIsWrittenWithTheDeliveryAndTheServedEntryAtItsRetirement (0.00s)
--- PASS: TestADeliveryOfNoEntryLeavesTheGivenEntryAndTheServedEntryAlone (0.00s)
--- PASS: TestABusyAnswerHoldsTheTaskUntilTheTurnEnds (0.03s)
--- PASS: TestABackgroundResultsTurnIsNotTheTasksTurn (0.02s)
--- PASS: TestATurnWhoseWorkEndedInAProviderErrorDoesNotRetireItsTask (0.00s)
ok  	github.com/sjawhar/legion/daemon/internal/supervise	1.134s
--- PASS: TestTheStoreRecordsWhoSuspendedAClaim (2.84s)
ok  	github.com/sjawhar/legion/daemon/internal/api	4.028s
VERDICT pass
```

The runs above include the boundary tests the assignment named: given entry, busy turn, background turn, the suspension record behind the resume rule, and idle release.

### Mutation controls at `a752a0ac`

Both completion guards were disabled (Job `daemon-go-k9tz5`); each test caught the repeated prompt:

```text
--- FAIL: TestACompletedPhaseTaskIsNotRepeatedOnTheSameSession (3.86s)
--- FAIL: TestDaemonBootRestoresTheWorkerWithoutRepeatingItsCompletedTask (3.06s)
--- FAIL: TestTheDaemonDoesNotRepeatACompletedTaskOnResume (179.12s)
```

Counting every error-free result as completed (Job `daemon-go-sgt58`) failed the three unproven statuses while the completed-status control passed:

```text
--- FAIL: TestAnUnprovenResultDoesNotSuppressTheNextPhaseTask/aborted (3.62s)
--- FAIL: TestAnUnprovenResultDoesNotSuppressTheNextPhaseTask/error (0.42s)
--- FAIL: TestAnUnprovenResultDoesNotSuppressTheNextPhaseTask/#00 (0.38s)
--- PASS: TestACompletedPhaseTaskIsNotRepeatedOnTheSameSession (4.41s)
```

The rollback test failed before the header's way-back transaction and passed with it. Both runs used PostgreSQL and `-race`:

```text
--- FAIL: TestTheWayBackOfCompletedPhaseAssignment (4.52s)
--- PASS: TestTheWayBackOfCompletedPhaseAssignment (5.69s)
```

The failing job was `daemon-go-8vpz2`; the passing job was `daemon-go-nklxt`. The passing snapshot includes the rollback files at commit `8383f2b75ba8`.

The restart test was re-run on main with its admission slot and numbered-entry fixture corrected (Job `daemon-go-4g9cr`). It failed because the restored worker received the duplicate task:

```text
--- FAIL: TestDaemonBootRestoresTheWorkerWithoutRepeatingItsCompletedTask (3.55s)
```

Historical control (superseded): the earlier rebuild passed these tests after the previous code failed. Review found that rebuild could discard owed actions; this head replaces it with a claim-write repair and removes the test that waited for a reread (`daemon-go-dqhth`, `daemon-go-q4dgx`).

```text
--- FAIL: TestARetirementAlreadyMadeKeepsItsCompletedPhase (0.01s)
--- FAIL: TestAnOwedRetirementAlreadyMadeKeepsItsCompletedPhase (0.00s)
--- FAIL: TestARetirementAlreadyMadeWaitsForTheStoredClaim (0.00s)
--- PASS: TestARetirementAlreadyMadeKeepsItsCompletedPhase (0.00s)
--- PASS: TestAnOwedRetirementAlreadyMadeKeepsItsCompletedPhase (0.00s)
--- PASS: TestARetirementAlreadyMadeWaitsForTheStoredClaim (0.00s)
```

Historical control (superseded): an owed pause could overwrite a completion whose retirement committed after its reply was lost. The earlier pause-specific preservation and its ordinary-pause test were replaced by revision-owned completion writes (`daemon-go-kw4n5`, `daemon-go-nzwz2`).

```text
--- FAIL: TestAnOwedPauseDoesNotEraseACommittedRetirement (0.00s)
--- PASS: TestAnOwedPauseDoesNotEraseACommittedRetirement (0.00s)
--- PASS: TestAnOwedRetirementAlreadyMadeKeepsItsCompletedPhase (0.01s)
--- PASS: TestAPauseClaimKeepsACompletionCommittedWhileItWaits (2.77s)
--- PASS: TestAnOrdinaryPauseCanClearACompletion (2.72s)
```

The historical PostgreSQL control held the claim-row lock until the pause write waited, then committed the completion. Disabling the old preservation branch failed that control while its ordinary-pause control passed (`daemon-go-sztv4`). Both the old branch and the named ordinary-pause test have since been replaced.

```text
--- FAIL: TestAPauseClaimKeepsACompletionCommittedWhileItWaits (2.56s)
--- PASS: TestAnOrdinaryPauseCanClearACompletion (2.52s)
```

The Claude bridge's recorded late-interrupt control failed before the status fix (Job `daemon-go-62g2c`) and passed after it (Job `daemon-go-qsdwv`):

```text
--- FAIL: TestInterruptedResultNeverReportsCompleted (0.07s)
--- PASS: TestInterruptedResultNeverReportsCompleted (0.06s)
```

The review's update-round control queues a phase-assignment start row; the background-work control drives a phase-assignment start through the outbox executor. Both fail before the recovery fix (Job `daemon-go-59c5n`):

```text
--- FAIL: TestAReplacedPhaseWorkerGetsItsUnfinishedTaskOnceWhenItsNewProcessIsReady (2.86s)
--- FAIL: TestARelaunchSentenceDeliveryLeavesAPhaseWorkerItsResumeTask (2.82s)
```

The round-ending-before-result control also fails before that fix (run `daemon-go-20261211T101316Z-abc7d87cc989-bb507bd358ebbc57`):

```text
--- FAIL: TestAnUpdateAnswerRemainsUnfinishedAfterTheRoundEnds (3.02s)
```

The focused recovery run passed after the update and background-work fix (Job `daemon-go-42lgz`):

```text
--- PASS: TestAReplacedPhaseWorkerGetsItsUnfinishedTaskOnceWhenItsNewProcessIsReady (0.47s)
--- PASS: TestAnUpdateAnswerRemainsUnfinishedAfterTheRoundEnds (3.03s)
--- PASS: TestARelaunchSentenceDeliveryLeavesAPhaseWorkerItsResumeTask (0.42s)
--- PASS: TestARelaunchSentenceDeliveryGivesWayToAPhaseWorkersResumeTask (0.39s)
--- PASS: TestEveryComeBackDeliversOwedWorkWithinTwoMinutes (3.68s)
```

Removing the no-turn guard made the no-turn control detect a false completion, while the completed-task control stayed quiet (Job `daemon-go-lwbsw`):

```text
--- FAIL: TestAPromptThatRanNoTurnKeepsItsPhaseTask (2.93s)
--- PASS: TestACompletedPhaseTaskIsNotRepeatedOnTheSameSession (3.52s)
```

The resume-news, promoted-start and silence-repair controls failed before their fixes and passed afterward (Job `daemon-go-cqmv6`). The passing snapshot also included the waiting-versus-silence test:

```text
--- FAIL: TestALevelResumeDoesNotCarryDesignNews (2.82s)
--- PASS: TestALevelResumeDoesNotCarryDesignNews (2.92s)
--- FAIL: TestAnAppendOnlyStartThatDeliversNothingRecordsOnlyTheEntryItsClaimHolds (3.06s)
--- PASS: TestAnAppendOnlyStartThatDeliversNothingRecordsOnlyTheEntryItsClaimHolds (3.23s)
--- FAIL: TestSilentPhaseWorkerGetsItsTaskAgainWithNoUpdateRound (2.92s)
--- PASS: TestSilentPhaseWorkerGetsItsTaskAgainWithNoUpdateRound (3.08s)
--- PASS: TestCompletedAssignmentPreservesExternalWaitAndSilenceRepair (3.13s)
--- PASS: TestASilentWorkerIsSentTheWorkOfTheEntryItIsBehind (3.04s)
--- PASS: TestParentWaitsHoldsEveryPhaseStart (29.54s)
```

### Completion interleaving baseline at `746c9c40`

The controls failed for the intended reason, while their non-invalidating controls passed. Six supervisor controls use new types and ran in earlier test forms at the baseline. `TestAnUpdateAnswerBeforeTheTurnFrameKeepsTheTaskOwed` was added after `746c9c40` and reads `PhaseAssignmentRevision`, which that baseline lacks; its baseline failure rests on the patch of job `daemon-go-dwwqf`. The reread control was corrected after its first fixture lacked a locator. Job `daemon-go-dwwqf` ran patch sha256 `1b10e6cbd1ed49e1a29735685e38b1bd82c61bde46712cc2b7592b98d16c7536`; the corrected reread control ran in `daemon-go-npjgw` with patch sha256 `eb1e390db3df5bf966852694759c3d4a814b8f257500cce915e6061683109e0a`.

```text
--- FAIL: TestOwedSuccessCannotOutliveBackgroundLoss (0.02s)
--- FAIL: TestAnOrdinaryUpdateCannotEraseACommittedRetirement (0.01s)
--- FAIL: TestAFalseDeathKeepsTheCompletedPhaseOfTheRunningProcess (0.00s)
--- FAIL: TestFalseDeathDisproofKeepsIndependentNewWork (0.01s)
--- FAIL: TestAHeldPauseCannotCertifyLostBackgroundWork (0.01s)
--- FAIL: TestAnUpdateAnswerBeforeTheTurnFrameKeepsTheTaskOwed (3.46s)
--- FAIL: TestRereadKeepsALaterUnwrittenBackgroundInvalidation
--- PASS: TestAnOwedRetirementAlreadyMadeKeepsItsCompletedPhase (0.00s)
--- PASS: TestACompletedPhaseTaskIsNotRepeatedOnTheSameSession (4.14s)
```

### Green for `2c028a23`: work-revision controls

Job `daemon-go-85jmk` ran the same production change with PostgreSQL, NATS and `-race`; the later changes at this head add claims inventory and query-plan fixtures, checked separately by `daemon-go-2q9d6`.

```text
--- PASS: TestOwedSuccessCannotOutliveBackgroundLoss (0.06s)
--- PASS: TestRereadKeepsALaterUnwrittenBackgroundInvalidation (0.05s)
--- PASS: TestAnOrdinaryUpdateCannotEraseACommittedRetirement (0.05s)
--- PASS: TestAFalseDeathKeepsTheCompletedPhaseOfTheRunningProcess (0.06s)
--- PASS: TestFalseDeathDisproofKeepsIndependentNewWork (0.06s)
--- PASS: TestAHeldPauseCannotCertifyLostBackgroundWork (0.05s)
--- PASS: TestAnUpdateAnswerBeforeTheTurnFrameKeepsTheTaskOwed (3.22s)
--- PASS: TestALateRetirementDoesNotRestoreCompletionAfterBackgroundLoss (0.05s)
--- PASS: TestAStaleDeliveryCannotCertifyANewerWorkRevision (0.16s)
--- PASS: TestAnOrdinaryClaimWriteCannotEraseAPhaseCompletion (2.84s)
--- PASS: TestTheWayBackOfPhaseWorkRevisionRemovesUnjudgeableEvidence (3.03s)
```

Those were the controls at `2c028a23`. Review changed the store contract: a stale certificate is now omitted and the delivery still retires, instead of refusing the entire transaction.

Removing the current-revision fence accepted the old delivery at revision 1 (`daemon-go-dn7jk`); removing the delivery's revision binding accepted it with a forged revision 2 (`daemon-go-58h9w`). In each job the ordinary-write control passed. Removing the rollback's evidence cleanup failed `TestTheWayBackOfPhaseWorkRevisionRemovesUnjudgeableEvidence`, while the schema rollback control passed (`daemon-go-2ncqn`).

Removing the legacy-delivery revision guard and the idempotent-retry return failed their respective tests while the ordinary-write control passed (`daemon-go-v88j7`):

```text
--- FAIL: TestALegacyDeliveryReplacementDoesNotInheritAWorkRevision (2.30s)
--- FAIL: TestAWorkRevisionRetryAppliesOnlyItsUncommittedSuffix (2.31s)
--- PASS: TestAnOrdinaryClaimWriteCannotEraseAPhaseCompletion (2.31s)
```

The full-daemon and boundary run at this head's tree passed all 33 named tests with `-race` on PostgreSQL and NATS (`daemon-go-xnf8l`):

```text
--- PASS: TestTheDaemonDoesNotRepeatACompletedTaskOnResume (111.36s)
--- PASS: TestAnIdleIssuesPodIsReleasedWithItsClaimsKeepingTheirPhaseAndTask (0.34s)
--- PASS: TestAnUpdateAnswerRemainsUnfinishedAfterTheRoundEnds (3.27s)
--- PASS: TestAnUnprovenResultDoesNotSuppressTheNextPhaseTask (1.50s)
```

### Review regressions at `2c028a23`

Job `daemon-go-8m5nl` ran the new tests against `2c028a23` with patch sha256 `2e376c4796d4c2d89652a05e41b7e05d95f0f598a8201208c6c2840ffd261e56`. The cuts below failed on the old code; the false-death and ordinary-write controls passed:

```text
--- FAIL: TestACommittedRetirementKeepsOwedActionsAndTheNextEvent (0.01s)
--- FAIL: TestAnUnknownActivityReportCannotPreserveCompletedWork (0.03s)
--- FAIL: TestAnOwedRetirementKeepsTheNewRegisteredSession (0.01s)
--- FAIL: TestAStaleCompletionDoesNotRefuseRetirement (2.86s)
--- PASS: TestAFalseDeathKeepsTheCompletedPhaseOfTheRunningProcess (0.02s)
--- PASS: TestAnOrdinaryClaimWriteCannotEraseAPhaseCompletion (2.77s)
```

The extracted revision transition's negative control (`daemon-go-rs92k`) removed the already-committed-prefix return. `TestWorkAdvanceAppliesOnlyTheUncommittedSuffix` and the PostgreSQL retry test failed; the false-death and ordinary-write controls passed.

The isolated activity control removed the check that a report follows the last turn. In `daemon-go-zrdct`, the pre-turn report case failed, while the missing-report, unreadable-report, fresh-empty-report and false-death cases passed. Patch sha256: `9060a5e47463b00aadec9e2ec356cd16cfce53751d3e23954c99a09f8edaed56`.

The isolated owed-action control restored the old rebuild without its refusal pacing (`daemon-go-hxnmq`, patch sha256 `10c6f4a6e6791ca33047cc9b87c984844a8aee5ed73a8bd6ba9147b18e029f4a`). `TestACommittedRetirementKeepsOwedActionsAndTheNextEvent` failed because the owed suspend did not run; `TestAnOwedRetirementAlreadyMadeKeepsItsCompletedPhase` passed.

Job `daemon-go-qk4w2` ran the `4c19abaf` review fixes with PostgreSQL, NATS and `-race` and passed all 33 named tests:

```text
--- PASS: TestACommittedRetirementKeepsOwedActionsAndTheNextEvent (0.02s)
--- PASS: TestAnUnknownActivityReportCannotPreserveCompletedWork (0.04s)
--- PASS: TestAnOwedRetirementKeepsTheNewRegisteredSession (0.01s)
--- PASS: TestAStaleCompletionDoesNotRefuseRetirement (0.38s)
--- PASS: TestWorkAdvanceAppliesOnlyTheUncommittedSuffix (0.01s)
--- PASS: TestRepairKeepsALaterUnwrittenBackgroundInvalidation (0.03s)
```

The repair test replaces the old `TestRereadKeepsALaterUnwrittenBackgroundInvalidation`; the two cases remain. Job `daemon-go-m7nbl` passed the transaction-boundary, claims inventory, matcher and query-plan checks.

At `4c19abaf`, CI's supervisor suite showed that the refusal rebuild immediately retried an unwritten loss before the probe window. Removing that retry and also dropping the loss made `TestARefusalRebuildKeepsUnwrittenBackgroundLoss` fail: the old completion counted again (`daemon-go-cw976`, patch sha256 `08b4d58235b92cb1cd3ac813d84cd9a64457ddd8e78325ff565b113b41368750`); the fresh-no-work and false-death controls passed. Retaining the loss as owed while pacing its write passed the new test and all 15 named refusal and recovery controls (`daemon-go-mncdl`, patch sha256 `1af4627106d188820df2913288a294ee934837486d0b0e2fedd1e74d87d62991`).

At `7710aea2`, CI found refusal visibility and action-order controls whose fixtures gave no activity report. Their intent is to test refused writes without background work, not the separate loss case. The fixtures now report no background work; they still check the stored row and every action. The formerly failing stall-backstop, death, prompt-retirement, registration-deadline, root and worker exits, held and idle suspensions, pause, stop, closes, relaunches and refused retirement cases all passed (`daemon-go-ldtg6`, patch sha256 `29cd30dbde6b38bc074ce8e38244b78fed736916badb4edade5e367866babb19`). The retained-loss control passed in the same run.

An update answer after its assignment retired must not invalidate that assignment's current completion. The new case passed on PostgreSQL with `-race` (`daemon-go-q7fxk`, patch sha256 `41bd64393c91f82b68037b651fc74d48520b34e44a27e12c066bfe0ec8eda72c`). Removing the update guard made that case fail while the interrupted-assignment control still passed (`daemon-go-w9jjr`, patch sha256 `568558e8bdfc3537a9af1dfc7fa1aff398d7be01425cdedd5a87784d42e39072`).

Main `22f21d03` adds the process-lifetime and owed-start fields to `claims`. The merge keeps those fields and this change's completion and revision fields in the same SELECT and matching scan order. `TestAClaimReadsCompletionAndProcessLifetimeTogether` passed both the populated-row and empty-row cases on PostgreSQL with `-race` (`daemon-go-6tj7b`). Swapping the completion session and process incarnation in the scan made the populated case fail while the empty case passed (`daemon-go-nhb5r`).

Main also contains migration `20261211093621`, newer than the first completion migration. On a database with every main migration recorded but neither completion migration, the upgrade applied both completion migrations and kept the later main migration (`daemon-go-fwknd`). Main without those two migrations failed the new test while its process-lifetime control passed (`daemon-go-4sblq`). A runner mutated to skip any missing migration older than the recorded main migration applied only one of the two and failed the test, while the process-lifetime control passed (`daemon-go-wvtxk`). Commit `0ec22e45` adds that upgrade test after the merge.

## Verification

- The complete supervisor package passed `go test -race -count=1 -timeout=75m .` at `5e90023c` (`daemon-go-8jbm8`). After the first main merge, the 11-package farm run (`daemon-go-svcp4`) passed build, vet and ten packages with PostgreSQL and NATS; the daemon package failed only the three Docker-backed tests below. At merge `daf9fb07`, farm jobs `daemon-go-t8t9v` and `daemon-go-pvgvk` passed the other ten packages with `-race`. Job `daemon-go-hj288` passed build and vet; the daemon package ran with `-race` and failed only those same three tests because the farm has no Docker CLI. The pull request's CI must judge those tests.
- I also ran `go build ./...` and `go vet` locally earlier by mistake, despite the farm-only instruction. Those were not run on the review-fix tree and are not the final verification.
- The full-daemon test `TestTheDaemonDoesNotRepeatACompletedTaskOnResume` starts a real daemon with its store, NATS, outbox and HTTP API. It walks the tester to completion through the shim frames, suspends and resumes it through the operator API, waits for the new launch's ready fact and the outbox, and asserts no repeated task. It then sends an explicit operator delivery and asserts that it arrives.
- At `4c19abaf`, CI's supervisor suite failed the refusal-window controls because the rebuild retried an invalidation immediately. `7710aea2` retains the invalidation as owed and defers the retry; those controls passed on the farm. CI then exposed refusal tests whose fixtures gave no activity report. At this head their no-background cases and the separate background-loss control passed; CI on this head is pending.
- At `0ec22e45`, [CI's envoy-go leg 3](https://github.com/cybermonklabs/legion/actions/runs/48927393125/job/150485527044) failed because `TestCommittedObserversAreRequestLocal` lacked `t.Parallel()`. The same failure occurred on [main run 48922842187, job 150470505063](https://github.com/cybermonklabs/legion/actions/runs/48922842187/job/150470505063). Main's `f7705423` adds the missing call.
- The farm worker has no Docker CLI. The `daf9fb07` daemon run could not run `TestTheWorkflowConnectsAsTheDaemonSeedOverThePaneSeed`, `TestTheWorkflowConnectsAsTheNatsSeedTheDaemonResolved`, or `TestDaemonPermissionsOnRealServers` for that reason. These three Docker-backed NATS tests run in the pull request's `lane:daemon_go_tests` CI instead.
- Assignment: the repeated-resume block of the INFRA-6726 plan, version 21. This is a separate blocking fix, not part of #8822.

### Hardening ledger

- `false_death_phase_completion_test.go`: the late-retirement control checks that the daemon's matcher rejects a stale certificate, rather than requiring physically empty columns. The approved invariant permits stale stored certificates. Paid off by `TestAStaleDeliveryCannotCertifyANewerWorkRevision`, which drove the production retirement through real PostgreSQL and passed in `daemon-go-85jmk`; both fence mutations above failed.
- `store/phase_work_test.go`, `supervise/retirementalreadymade_test.go` and `daemon/podupdate_ready_task_test.go`: review changed the required representation and retirement behavior. The replacement controls for owed actions, mismatched certificates and interrupted work passed at `4c19abaf`; the isolated action and activity mutations above failed as intended. The affected-package suite remains open.
- `supervise/rebuild_test.go`, `supervise/refusedend_test.go` and `supervise/writefirst_test.go`: refusal-only controls use an explicit fresh no-background report so they exercise pacing without a simultaneous work-loss invalidation. The new `TestARefusalRebuildKeepsUnwrittenBackgroundLoss` covers the distinct loss case. Both sets passed in `daemon-go-mncdl`, and the loss-dropping control failed in `daemon-go-cw976`; the affected-package suite remains open.
- `supervise/rebuild_test.go` and `supervise/writefirst_test.go`: the refusal visibility and action-order scenarios use explicit fresh no-background reports. Their claims still must match the stored row and the refused decision must still act on nothing; the separate loss-and-refusal control covers an unknown or lost background job. The full supervisor suite passed in `daemon-go-8jbm8` and those cases plus the loss control passed in `daemon-go-ldtg6`. The affected-package suite remains open.

**Threads:** 0 resolved, 0 unresolved.
**Fast-follow:** none.
**Chain:** not stacked.

Dispatch: INFRA-2811
Omp-Session: 01a26242-9b4d-71d0-bf2d-29a55fc773e9
