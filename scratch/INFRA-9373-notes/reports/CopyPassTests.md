# CopyPassTests: batched copy pass, tests, registers (INFRA-9373)

Status: DONE_WITH_CONCERNS. Every named test passes on a Job on the label that holds it, and every control fails for its own reason. The concerns are under "For Main and the architect".

## Files changed (workspace infra-9373, uncommitted)

The full list is in `merge2/copypass-paths.txt` (97 paths; twobuild and envoy-client files excluded). The patch is `merge2/copypass-main.patch` (leak-check exit 0).

Production:
- **store/moved_posts_copy.go**
  - The batch takes the progress row `for update` before it sets `lock_timeout` (v277 point 2).
  - When the last step ends, the record's step becomes `ended`, with `done` still false. `CopyMovedPosts` returns `done=true` only when its first read finds the copy done; that read is then the only statement it sends.
  - New `MarkMovedPostsCopyDone`.
  - New exported step names: MovedPostsCopyComments and MovedPostsCopyBlockStates.
  - embedding_window_states and its `_dropped` step take their rows by the keyset first. They join by the uuid key, and the cursor and count come from the keyed rows. CopyPassMeasure measures this form; Main asked for it.
  - The `batch:` values are CopyPassMeasure's; I did not touch them. Each value is now that step's first batch size and its ceiling.
  - Batch sizing: `nextMovedPostsCopyBatch(rows, held, target, floor, ceiling)` is a pure function. After a hold past the 500 ms target (`movedPostsCopyHold`) the next batch is half, never below the floor. After a hold under half the target it is up to double, never above the ceiling. Between the two it stays the same. `movedPostsCopyFloor(ceiling)` is `max(ceiling/16, 1)`: four halvings. A hold past the target at that size is a wait for a base writer's lock, which `lock_timeout` ends; a smaller batch does not save it.
  - `CopyMovedPosts` keeps the run's current step (`movedPostsCopyStepRun`): its batch count, smallest and largest size, longest hold, and next size. When the step ends it logs `dispatch: a step of the copy of the moved posts has ended` with `step`, `batches`, `smallest_batch`, `largest_batch` and `longest_hold`. A step of one statement logs sizes of 0.
  - `BatchRows > 0` fixes every batch's size, so the tests that set it are not affected by the sizing.
  - `copyMovedPostsBatch` and `tryCopyMovedPostsBatch` take `size func(copyStep) int`. `copyBatchResult` carries `size` and `ceiling`.
  - A batch that reads fewer rows than its size ends its step, in the same transaction. Before, the step needed one more batch that read no row. A source row past the batch's snapshot was written after the arm, so the mirror carries it, as it carries a write to a row no batch has reached. With BatchRows 1 (every lock and pause test), a batch reads its full size until the empty one, so those tests behave as before.
  - The batch's three settings (lock_timeout 500 ms, plan_cache_mode, the guard) are one `select set_config(…), set_config(…), set_config(…)` statement instead of three. It is still after the record's `for update` read.
  - Why: in round 4 (run 20261224T102758Z-73716c980e11-8d97), 9 of 12 traces passed, but each took 14 s against 2.7 s for the replay before this change (run 20261224T054107Z-8a8774da62f4-d560). Three traces then gave up at the binary's 60 s deadline: replay_test.go:530 "waiting for the copy of messages to hold at its pause" and :554 "… to commit". The copy over a near-empty database cost about 16 round trips a step (two batches of eight), over 47 steps. It now costs about 6 a step.
- **store/README.md** (the copy paragraph): one sentence on the sizing rule and the step log.
- **store/moved_posts_copy_rootless.go** (new): the rootless step's SQL, unchanged, as a package-level const. threadwrites needs one site per write, and a function would make projectionwrites and itemwriters treat it as a comments writer. The deleted migrations had no such writer.
- **store/storetest/moved_posts_copy.go**: `CopyMovedPosts` runs the steps, then marks the copy done. It drains nothing.
- **storetest/BUILD.bazel**: changed by gazelle.
- **store/BUILD.bazel**: `post_mirror_model_code` adds the progress migration and both copy files.
- **Migration headers** (comments only): 20261224054919, 091009, 091134 and 091136.
- **cmd/dispatch/migrate.go**: `copyMovedPosts(ctx, db, budget)` replaces drainCopiedBlockTexts. It runs the copy. If the record was done, it returns. Otherwise it drains under the budget (logs on failure, never fails the pass), then marks done.
- **cmd/dispatch/release_passes.go**: the pass calls copyMovedPosts.
- **docs/moved_block_texts.go:241**: comment only.
- **Lint registers**
  - messagetables: `Exemption.File`; entries for `moved_posts_copy.go` (movedPostsCopySteps, movedThreadWalk, owedQueueSteps) and `moved_posts_copy_rootless.go` (movedRootlessComments). New store fixtures show the same holder name, and an `init`, refused in another file.
  - indexwriters: key `store/moved_posts_copy.go#movedPostsCopySteps`.
  - threadwrites: two package-level sites, and their rows in `api/own_dismiss_test.go`.
  - itemwriters: owedQueueSteps (owed queues, no item row); the census counts are now 32/14.
  - projectionwrites: RuntimeTableSites `store.owedQueueSteps`, insert into / delete from `queue`.
- **Model**: post_mirror.qnt comments, README, fault-patch contexts (all five pass `git apply --check`), tests/models/manifest.json.

Tests:
- **moved_posts_copy_test.go**
  - Every test is ported.
  - New TestACopyBatchHoldsNoBaseRowPastItsCommit and TestACopyBatchRetriesALockCycle.
  - New TestTwoCopyRunnersTakeDifferentBatches (v278): the first runner is held inside its batch until the second has waited more than 10 s on the record; every batch commits in one attempt.
- **store/moved_posts_copy_sizing_test.go** (new, package store): TestTheCopyBatchSizeFollowsItsHold. It checks the floor (312 for a ceiling of 5,000, and 1 for a ceiling of 10), halving, the floor clamp, doubling, the ceiling clamp, and keeping the size between half the target and the target. It also checks that ten slow batches stop at the floor and that ten fast ones reach the ceiling again.
- **Other store tests**: moved_posts_mark, moved_comment_vectors, mirror_arming, windows_parked, search_path, mirror and carry comments.
- **postmirror/replay_test.go**
  - The replay migrates to the newest migration.
  - It renames and wraps mirror_thread_head, so a batch of production size pauses on the pause post after its snapshot. The model's writes therefore land inside the batch's read, as they did before.
  - The copy actions stop at their steps.
- **cmd/dispatch/migrate_test.go**: an undoneReleasePass row, and the drain test rewritten to v277's three rows.
- **cmd/dispatch/dropped_schema_test.go** (row 23): the seed resets the record, runs `copyMovedPosts` (copy, drain, done mark) and asserts `done` before the drop script (v278).

## Pod runs (`slot.sh`, `$LEGION_TEST_PG_DSN`)

Log `merge2/copypass-pod-green.log`, all PASS:
- TestTheCopyMakesARowAnEarlierTriggerCarriedEqual
- TestTheCopyWritesNoMessageSideRow
- TestAWriteThatCommitsDuringTheCopyIsKept
- TestTheCopyCarriesEveryMessage
- TestTheCopyOwesNoBlockOfAMovedPost
- TestACopyBatchHoldsNoBaseRowPastItsCommit (23.76s)
- TestACopyBatchRetriesALockCycle (33.69s)
- TestTwoCopyRunnersTakeDifferentBatches (47.21s)
- TestEachMessageShapeIsCarriedIntoItsComment
- TestEveryWindowOfAMovedPostCarriesTheMark
- TestTheMovedCopiesFollowTheirWindows
- TestNoMirrorCarriesBeforeItsArm (all subtests)
- TestAPendingMessageWindowIsParked
- TestEveryFunctionOfThisReleaseRunsWithAnEmptySearchPath
- the three messagetables tests

TestTheMirrorAgreesWithItsModel cannot run in the pod: "pinned quint not on PATH". It runs on the Job.

After the window-states fix (log `copypass-pod-windows.log`), PASS: TestAPendingMessageWindowIsParked, TestTheCopyWritesNoMessageSideRow, TestEachMessageShapeIsCarriedIntoItsComment, TestTheCopyMakesARowAnEarlierTriggerCarriedEqual, TestTheMovedCopiesFollowTheirWindows, TestTwoCopyRunnersTakeDifferentBatches.

After the rootless move (log `copypass-pod-rootless.log`), PASS: TestTheCopyCarriesEveryMessage, TestEachMessageShapeIsCarriedIntoItsComment, and the two messagetables fixture tests.

Batch sizing:
- Red first, against a stub that returned its input (job output, not kept in a log): `--- FAIL: TestTheCopyBatchSizeFollowsItsHold` "the floor of a step measured at 5000 rows is 5000, want a sixteenth of it, 312", along with 5 other lines.
- Green (log `copypass-pod-sizing.log`, exit 0): PASS TestTheCopyBatchSizeFollowsItsHold, TestTheCopyCarriesEveryMessage, TestACopyBatchHoldsNoBaseRowPastItsCommit, TestEachMessageShapeIsCarriedIntoItsComment, TestTheCopyOwesNoBlockOfAMovedPost, TestACopyBatchRetriesALockCycle, TestTwoCopyRunnersTakeDifferentBatches. The log has 239 per-step lines, e.g. `step=comments batches=2 smallest_batch=500 largest_batch=500 longest_hold=434.262134ms`.
- Control `controls/copypass-sizing.control.diff`, with no floor clamp (log `copypass-pod-sizing-control.log`, exit 1): `--- FAIL: TestTheCopyBatchSizeFollowsItsHold` "a slow batch near the floor halves only to it: after 400 rows held 2s the next batch is 200 rows, want 312" … "a run of slow batches went to 156 rows, below the floor 312". The diff was reversed after the run, and line 83 again reads `return max(rows/2, floor)`.
- The retry and hold control diffs were made again against the new file (`controls/copypass-retry.control.diff`, `copypass-hold.control.diff`), and both pass `git apply --check`. The hold control now runs AfterBatch inside the batch's transaction, before its commit. The runners, drain and row23 controls still apply unchanged.

Controls in the pod (log `merge2/copypass-pod-controls.log`). Each diff is applied, the test is run, and the diff is reversed:
- retry removed (`controls/copypass-retry.control.diff`):
  `--- FAIL: TestACopyBatchRetriesALockCycle` "a batch of the copy of the moved posts met a held lock 1 times: … (SQLSTATE 55P03)"
- step as one transaction (`copypass-hold.control.diff`):
  `--- FAIL: TestACopyBatchHoldsNoBaseRowPastItsCommit` "the probe's edit of the message the first batch copied: … (SQLSTATE 55P03)"
- lock_timeout before the record (`copypass-runners.control.diff`):
  `--- FAIL: TestTwoCopyRunnersTakeDifferentBatches` "the second runner: a batch … met a held lock 10 times: read the record … (SQLSTATE 55P03)"

## Gazelle

Command: `slot.sh bazel --output_user_root=$TMPDIR/bazel --host_jvm_args=-Xmx1536m run --jobs=2 --local_resources=cpu=2 --local_resources=memory=2048 --spawn_strategy=standalone //:gazelle`, then shutdown. Exit 0; it changed only `storetest/BUILD.bazel`. The first try, without `--spawn_strategy=standalone`, failed in linux-sandbox under gVisor.

## Jobs at 73716c98

- First round (green 20261224T071959Z-73716c980e11-153b, and 5 controls -bd04/-2bfa/-8638/-7f73/-30f1): the build failed in nogo. projectionwrites flagged the rootless step, which was then a function, and owedQueueSteps' runtime tables. Both are fixed above. No test ran in that round.
- Second round (patch made before the sizing). It does not count:
  - green2 (run 20261224T074536Z-73716c980e11-123f): the build passed (`build exit=0`). The Job was then deleted with no exit line and no artifacts, so no test result exists.
  - The five controls ctl2-drainoff -0e5a, ctl2-drainall -031e, ctl2-drainerr -fb88, ctl2-draindone -e5db and ctl2-row23 -faff all show the label PASSED. Each log says `testing: warning: no tests to run`. I placed the labels with fnv32a(name) % shards, which was the brief's rule, and that rule is wrong.
- **Shard rule.** The vendored rules_go testmain (`external/rules_go+/go/tools/builders/generate_test_main.go:151`) puts the test at position `i` in shard `i % shards`. The list holds the test files in sorted srcs order after build tags, then declaration order in each file.
  - `/legion/scratch/tmp/tmp.8EqN3TMIIu/shards.py` places a test by `go list` alone, with no compile. Its count for cmd/dispatch is 503, which matches the Job wrapper's "of the 503 tests".
  - A test that a part names (`-test.run` in its args) runs in that part. The part's args are parsed after `TESTBRIDGE_TEST_ONLY` is set, so they override `--test_filter` (generate_test_main.go:197-237).
  - So TestMigrateExitsNonZeroWhenARequiredPassFails and TestMigrateWaitTimesOutNamingEveryMissingPrerequisite run in `dispatch_migrate_bounds_test`. The api message-route and inbox tests run in the `api_release_one_<part>_test` parts.
  - Main agreed, and asked that a run count only where the test's own `--- PASS`/`--- FAIL` line is in the log.
- Third round (patch `copypass-main.patch`: 100 files, leak-check exit 0, sizing included), at 73716c98:
  - green3: `copypass-labels3.txt` holds 65 labels on the right shards. They cover every test of the changed test files, every test of migrate_test.go, dropped_schema_test.go and readyz_test.go, the migrate-bounds part, the 7 api release-one parts that hold the ported api tests, `//packages/envoy/internal/dispatch/store:store` (nogo validations), postmirror and `//packages/envoy/internal/lint/...`. Filter `copypass-filter3.txt` (77 names).
  - Controls, each as `copypass-main.patch` plus its control diff (`controls/copypass-<v>.job3.patch`):
    - hold: store_test_shard_19
    - retry: shard_20
    - runners: shard_21
    - sizing: shard_13
    - drainoff, drainall, drainerr and draindone: dispatch_test_shard_17
    - row23: dispatch_test_shard_20
  - Results are below, under "Round 3 results".

## Round 3 results

Controls. Each failed for its own reason, on the label that holds its test, with `build exit=0`. Run ids are `gs://<build-bucket>/out/legion/<id>`:

| Control (diff) | Run | Label | Failing line |
|---|---|---|---|
| hold: the step as one transaction (`copypass-hold`) | 20261224T084851Z-73716c980e11-5e9c | store_test_shard_19 | `--- FAIL: TestACopyBatchHoldsNoBaseRowPastItsCommit` moved_posts_copy_test.go:737 "the probe's edit of the message the first batch copied: ERROR: canceling statement due to lock timeout (SQLSTATE 55P03)" |
| retry: no retry (`copypass-retry`) | 20261224T084852Z-73716c980e11-7052 | store_test_shard_20 | `--- FAIL: TestACopyBatchRetriesALockCycle` moved_posts_copy_test.go:810 "a batch of the copy of the moved posts met a held lock 1 times: … (SQLSTATE 55P03)" |
| runners: lock_timeout before the record (`copypass-runners`) | 20261224T084851Z-73716c980e11-6a90 | store_test_shard_21 | `--- FAIL: TestTwoCopyRunnersTakeDifferentBatches` moved_posts_copy_test.go:921 "the second runner: a batch … met a held lock 10 times: read the record … (SQLSTATE 55P03)" |
| sizing: no floor clamp (`copypass-sizing`) | 20261224T084852Z-73716c980e11-e9f6 | store_test_shard_13 | `--- FAIL: TestTheCopyBatchSizeFollowsItsHold` moved_posts_copy_sizing_test.go:43 "a slow batch near the floor halves only to it: after 400 rows held 2s the next batch is 200 rows, want 312"; :49 "a run of slow batches went to 156 rows, below the floor 312" |
| drainoff: no drain (`copypass-drainoff`) | 20261224T084919Z-73716c980e11-5203 | dispatch_test_shard_17 | `--- FAIL: TestTheMigrateStepDrainsTheCopiedBlockTexts/drained` migrate_test.go:579 "migrate recorded 0 texts of …081 at revision 1, want one for each of its 4 blocks"; `/the_drain's_context_ended` :618 "logged 0 failure lines … want one with the context's error" |
| drainall: drain not limited to revision 1 (`copypass-drainall`) | 20261224T084853Z-73716c980e11-e703 | dispatch_test_shard_17 | `--- FAIL: …/drained` migrate_test.go:589 "the edited post queues the revisions [] and records 0 texts at revision 2, want revision 2 left for the arm with no text" |
| drainerr: a drain error fails the pass (`copypass-drainerr`) | 20261224T084852Z-73716c980e11-60c9 | dispatch_test_shard_17 | `--- FAIL: …/the_drain's_context_ended` migrate_test.go:600 "the copy's release pass with its drain's budget already past: … context deadline exceeded, want no error" |
| draindone: drain whatever the done read gives (`copypass-draindone`) | 20261224T084852Z-73716c980e11-5ea6 | dispatch_test_shard_17 | `--- FAIL: …/done_with_the_queue_dropped` migrate_test.go:641 "migrate over a done copy read the dropped texts queue: … relation \"comment_block_texts_owed\" does not exist" |
| row23: read a message table before done (`copypass-row23`) | 20261224T084851Z-73716c980e11-b31e | dispatch_test_shard_20 | `--- FAIL: TestTheHeadServesOnTheDroppedSchema` dropped_schema_test.go:355 "Dispatch exited before it became healthy", whose last line is `dispatch: copy the moved posts to the comment side` error="count the messages: ERROR: relation \"messages\" does not exist (SQLSTATE 42P01)" |

green3 (run 20261224T084851Z-73716c980e11-bb12). The test command was killed at 3600 s, but the Job ran to its end, so I took its artifacts from the bucket.
- `build exit=0`. The build covers `//packages/envoy/internal/dispatch/store:store` with its nogo validations, and every label.
- Each wrapper's declared count matches the placement: store 607, cmd/dispatch 503, docs 1574 and api 5136 (the last two under `--config=ci`'s race tag, which drops the `!race` files).
- The Job ended `Failed` with exit 3. Each failing label is explained below.

These tests passed. Each has its own `--- PASS` line in `copypass-green3.art/out/labels/bazel.log`; the bracket is the label that ran it:
- PASS TestABaseReplyToAMessageTheCopyHasNotReachedCarriesItsParentFirst (37.24s) [internal/dispatch/store:store_test_shard_28]
- PASS TestABaseWriteToAMessageTheCopyHasNotReachedCarriesItWholeFirst (26.86s) [internal/dispatch/store:store_test_shard_27]
- PASS TestACopyBatchHoldsNoBaseRowPastItsCommit (28.67s) [internal/dispatch/store:store_test_shard_19]
- PASS TestACopyBatchRetriesALockCycle (31.01s) [internal/dispatch/store:store_test_shard_20]
- PASS TestADeleteOnEitherSideLeavesNoCopyOfTheDeletedText (54.46s) [internal/dispatch/store:store_test_shard_25]
- PASS TestAMigrateKilledAfterACommittedFillBatchEndsAsOneUninterruptedRun (7.32s) [cmd/dispatch:dispatch_test_shard_19]
- PASS TestAMovedPostKeepsItsBlockIdsOnAReleaseOneEdit (68.26s) [internal/dispatch/store:store_test_shard_24]
- PASS TestAPendingMessageWindowIsParked (44.66s) [internal/dispatch/store:store_test_shard_3]
- PASS TestAProcessDoesNotRegisterWhileItsAssetsAreGone (7.45s) [cmd/dispatch:dispatch_test_shard_21]
- PASS TestAProcessRollsBackRegistrationWhenAnOlderPruneDeletesItsBuild (4.43s) [cmd/dispatch:dispatch_test_shard_22]
- PASS TestAReadyServerReadsNoReleasePrerequisiteAgain (29.68s) [cmd/dispatch:dispatch_test_shard_5]
- PASS TestAReadyServerTurnsNotReadyWhileTheDatabaseIsUnreachable (3.42s) [cmd/dispatch:dispatch_test_shard_3]
- PASS TestAStepOffServerAnswersReadyzOnceItListens (2.84s) [cmd/dispatch:dispatch_test_shard_4]
- PASS TestAStepOnProcessWhoseRegistrationConnectionDropsRegistersOnceTheDatabaseIsBack (4.00s) [cmd/dispatch:dispatch_test_shard_18]
- PASS TestAStepOnProcessWithoutADashboardKeepsTheDatabaseDiagnosticUntilItsRegistrationConnectionRecovers (22.96s) [cmd/dispatch:dispatch_test_shard_19]
- PASS TestAWriteThatCommitsDuringTheCopyIsKept (73.18s) [internal/dispatch/store:store_test_shard_16]
- PASS TestAnAllowedReaderThatNamesNoMessageTableIsReported (9.85s) [internal/lint/messagetables]
- PASS TestEachMessageShapeIsCarriedIntoItsComment (25.24s) [internal/dispatch/store:store_test_shard_12]
- PASS TestEachOwnWriteThatDismissesNamesItsCountOnItsLine (11.47s) [internal/dispatch/api:api_test_shard_4]
- PASS TestEveryFunctionOfThisReleaseRunsWithAnEmptySearchPath (0.01s) [internal/dispatch/store:store_test]
- PASS TestEveryOwedRecordTableIsAPair (29.05s) [internal/dispatch/store:store_test_shard_30]
- PASS TestEveryTriggerOnAMirroredTableIsSorted (49.22s) [internal/dispatch/store:store_test_shard_29]
- PASS TestEveryWindowOfAMovedPostCarriesTheMark (44.76s) [internal/dispatch/store:store_test_shard_22]
- PASS TestEveryWriteToAMovedPostReachesTheOtherSide (72.37s) [internal/dispatch/store:store_test_shard_26]
- PASS TestMigrateAppliesEveryEmbeddedMigrationAndEveryPassThenExitsZero (7.02s) [cmd/dispatch:dispatch_test_shard_6]
- PASS TestMigrateAttachesThisBuildsTextTreePartition (4.61s) [cmd/dispatch:dispatch_test_shard_15]
- PASS TestMigrateExitsNonZeroWhenARequiredPassFails (57.35s) [cmd/dispatch:dispatch_migrate_bounds_test]
- PASS TestMigrateExitsNonZeroWhenTheOutsideAnchorCountCannotBeRead (1.53s) [cmd/dispatch:dispatch_test_shard_9]
- PASS TestMigrateExitsNonZeroWhenThePruneFails (1.73s) [cmd/dispatch:dispatch_test_shard_13]
- PASS TestMigrateExitsNonZeroWhenThePublishFails (2.34s) [cmd/dispatch:dispatch_test_shard_11]
- PASS TestMigrateGivesEachProjectItsMovedCommentVectorPartition (0.00s) [cmd/dispatch:dispatch_test_shard_16]
- PASS TestMigrateLogsTheOutsideAnchorCountEvenWhenItIsZero (2.78s) [cmd/dispatch:dispatch_test_shard_8]
- PASS TestMigratePublishesThisBuildsAssetsAndPrunesBeyondTheNewest (0.54s) [cmd/dispatch:dispatch_test_shard_12]
- PASS TestMigrateRecordsNoParentStatusReceiptWhenAReopenFails (2.13s) [cmd/dispatch:dispatch_test_shard_21]
- PASS TestMigrateRefusesATextTreesARollbackLeftPlain (0.36s) [cmd/dispatch:dispatch_test_shard_14]
- PASS TestMigrateRefusesAnInvalidConfigurationBeforeItTouchesTheDatabase (0.15s) [cmd/dispatch:dispatch_test_shard_5]
- PASS TestMigrateRepairsTheParentStatusesOnEveryRun (2.91s) [cmd/dispatch:dispatch_test_shard_20]
- PASS TestMigrateWaitTimesOutNamingEveryMissingPrerequisite (38.64s) [cmd/dispatch:dispatch_migrate_bounds_test]
- PASS TestMigrateWaitWaitsForTheAssetsAfterTheDDLThenExitsZero (13.06s) [cmd/dispatch:dispatch_test_shard_23]
- PASS TestMigrateWritesNoServerProcessesRowAndAnnouncesNothing (0.61s) [cmd/dispatch:dispatch_test_shard_7]
- PASS TestNoMirrorCarriesBeforeItsArm (0.02s) [internal/dispatch/store:store_test_shard_23]
- PASS TestReadyzAnswersWhileEveryPooledConnectionIsHeld (0.08s) [cmd/dispatch:dispatch_test_shard_24]
- PASS TestReadyzAnswersWithinASecondWhileTheFileStoreProbeIsHeld (3.65s) [cmd/dispatch:dispatch_test_shard_23]
- PASS TestReadyzIsReadyOverADatabaseANewerBuildMigratedFurther (1.20s) [cmd/dispatch:dispatch_test_shard_2]
- PASS TestReadyzNamesAMiddleMigrationBelowTheHighest (1.84s) [cmd/dispatch:dispatch_test_shard_13]
- PASS TestReadyzNamesAnIncompletePassOrAbsentAssets (9.61s) [cmd/dispatch:dispatch_test_shard_14]
- PASS TestReadyzNamesEveryMissingPrerequisiteAtOnce (1.66s) [cmd/dispatch:dispatch_test_shard_15]
- PASS TestReadyzNamesTheDatabaseWhileItIsUnreachableAndRecovers (5.17s) [cmd/dispatch:dispatch_test_shard_12]
- PASS TestReadyzNamesTheDatabaseWhileItWaitsToRegister (7.70s) [cmd/dispatch:dispatch_test_shard_17]
- PASS TestReadyzNamesThisBuildsAssetsPrunedWhileItWaitsToRegister (5.74s) [cmd/dispatch:dispatch_test_shard_20]
- PASS TestReadyzRecoversOnTheNextProbeWhileTheTimedOutConnectionIsHeld (1.41s) [cmd/dispatch:dispatch_test]
- PASS TestReadyzWaitsForThisProcessToJoinTheRegistry (4.09s) [cmd/dispatch:dispatch_test_shard_16]
- PASS TestTheCopyBatchSizeFollowsItsHold (0.00s) [internal/dispatch/store:store_test_shard_13]
- PASS TestTheCopyCarriesEveryMessage (34.99s) [internal/dispatch/store:store_test_shard_17]
- PASS TestTheCopyMakesARowAnEarlierTriggerCarriedEqual (27.76s) [internal/dispatch/store:store_test_shard_14]
- PASS TestTheCopyOwesNoBlockOfAMovedPost (40.10s) [internal/dispatch/store:store_test_shard_18]
- PASS TestTheCopyWritesNoMessageSideRow (37.49s) [internal/dispatch/store:store_test_shard_15]
- PASS TestTheDroppedSchemaReplacesEveryFunctionThatReadsAMessageTable (0.60s) [cmd/dispatch:dispatch_test_shard_18]
- PASS TestTheHeadServesOnTheDroppedSchema (69.04s) [cmd/dispatch:dispatch_test_shard_20]
- PASS TestTheMessageTablesAllowListIsEmpty (0.00s) [internal/lint/messagetables]
- PASS TestTheMigrateStepDrainsTheCopiedBlockTexts (28.91s) [cmd/dispatch:dispatch_test_shard_17]
- PASS TestTheMovedCopiesFollowTheirWindows (61.83s) [internal/dispatch/store:store_test_shard_11]
- PASS TestTheRuleRefusesEachFormThatNamesAMessageTable (11.48s) [internal/lint/messagetables]
- PASS TestTheStampedHeadAnnouncesItReadsNoMessageTable (1.69s) [cmd/dispatch:dispatch_test_shard_19]
- PASS TestTheWritersOwnAnswerOrDeclineDismissesTheThreadAndTheirReplyKeepsIt (21.72s) [internal/dispatch/api:api_test_shard_4]
- PASS TestTwoCopyRunnersTakeDifferentBatches (54.74s) [internal/dispatch/store:store_test_shard_21]
- PASS TestTwoMigrateRunsAtOnceApplyEachMigrationAndPassOnce (7.30s) [cmd/dispatch:dispatch_test_shard_18]
- PASS TestTwoMigrateRunsAtOnceRepairEachParentOnce (1.76s) [cmd/dispatch:dispatch_test_shard_22]
- Ported api tests in the release-one parts: PASS TestAKeyedMessageWriteRepeatedOnReleaseOneAnswersTheFirstPost (3.36s), TestAKeptSendResumesOnTheRouteItWentOutOn (3.36s), TestAMessageWriteAppendsCommentCreated (3.55s), TestAnOlderPluginsMessageReplyToADirectPostIsStored (1.98s), TestAPersonsDirectPostReplyMarksTheSessionsRepliesRead (6.20s), TestAnUnknownSessionIsQueuedForAMessageRoutePostAndNotForAnIssueComment (0.00s), TestAConfirmedSuccessorsReadOfADirectPostNamesTheSessionItReplaced (5.94s), TestAQueuedIssueMessageReachesItsSessionWhenItRegisters (4.16s), TestTheAgentInboxCountsWhatTheConversationShows (0.44s), TestTheInboxReadTypeMessageReadsAsComment (11.41s), TestTheMarkKindMessageReadsAsComment (11.26s), TestTheCommentThreadsListTakesPersonNone (0.40s), TestAMovedPostsReferenceAndWebAddressOpenItsComment (12.14s).

Failing labels in green3, with the cause of each:
- **postmirror_test**: `--- FAIL: TestTheMirrorAgreesWithItsModel` (29.50s). Every trace gave up at replay_test.go:530, "waiting for the copy of messages to hold at its pause … before the test binary's deadline" (60 s, under race).
  - The goroutine stacks show the copy still at its first statement (moved_posts_copy.go:892, `pool.QueryRow`). Its new pool connection is waiting on the server's SCRAM reply (`rxSASLFinal`).
  - The other traces are also waiting on the server, in their drain and embed transactions (replay_test.go:454, 483). So the server answered nothing for about 20 s.
  - In the same window the api parts could not build their template in 24 s.
  - In the pod, with Quint installed by `.github/actions/install-model-tools/install.sh` (log `merge2/copypass-pod-replay.log`), it passes: `--- PASS: TestTheMirrorAgreesWithItsModel (32.31s)`, all 12 traces, with 12 copyStart and 12 copyEnd actions.
  - I ran it again alone in round 4.
- **api_release_one_{acceptances_and_answer_routes, direct_post_delivery, inbox_marks_and_replies, agent_lists_and_side_questions}_test**: each part has a 60 s deadline.
  - "storetest: Open's template … could not be made after 23.946s", then "panic: test timed out after 4.239s" or "after 28.451s".
  - TestEachMessageRouteAnswersInItsShapeFromComments failed at 0.00s on that template error, and TestACarriedBaseMessageToAnUnknownSessionIsQueued never started.
  - TestTheMessageReplyRoutesOnADirectPostCheckTheSessionRule/the_broker's_delegated_token gave up "collateral", after the binary's deadline.
  - TestABaseSenderTakesNoReleaseOneAttempt and TestReleaseOneTakesWhatEachGuardSkipLeaves fail on "the base at a8f01faa… carries no guard: guardSkipSites holds no copy of the guard's skip". They read the Job's base commit (LEGION_BASE_SHA), not this change.
  - I ran these parts again in round 4, and the three api tests in the pod.
- **api_test_shard_4, _7, _8**: the tests that ran passed.
  - Each label fails in its `database_skips_check`: "EXPECTED_SKIPS names … TestWriteAdviceOnALongIssueHistoryAnswersUnderTwoSeconds, which the report … does not hold". The filter leaves out the expected skip of that shard.
  - _7 and _8 ran no test, because I first placed the api tests without the race tag.
- **Not run in green3**:
  - The six docs tests and TestAnOwnWriteOnAThreadTheInboxDoesNotListWritesNoDismissal: wrong shards, because I placed them without the race tag.
  - TestMigrateHelpExitsZeroAndOpensNoDatabase and TestNamesMessageReadsAStatementAsTheRuleDoes: my names list joined two names into one.
  - All are in round 4.

## Round 4 (run 20261224T102758Z-73716c980e11-8d97, labels `copypass-labels4.txt`, filter `copypass-filter4.txt`)

- `build exit=0`. Passed, each with its own `--- PASS` line:
  - docs: TestTheEmbeddingsCopyEndsAndTheGateReadsIt (32.46s), TestTheEmbeddingsCopyHoldsAtMostOneBatchOfKeys (55.12s), TestTheEmbeddingsCopySkipsAnOwnerAWriterHolds (13.19s), TestTheKeyTriggersWaitForAHeldBatch (78.50s), TestTheVectorPassBringsBackNoRemovedWindow (39.04s), TestAWindowWriteRacingABatchKeepsNoDroppedWindow (24.31s). These ran on docs_test_shard_55 to _60.
  - api: TestAnOwnWriteOnAThreadTheInboxDoesNotListWritesNoDismissal (3.04s, api_test_shard_5), TestTheWritersOwnAnswerOrDeclineDismissesTheThreadAndTheirReplyKeepsIt (96.07s) and TestEachOwnWriteThatDismissesNamesItsCountOnItsLine (47.31s), both on api_test_shard_4.
  - TestMigrateHelpExitsZeroAndOpensNoDatabase (0.24s, dispatch_test_shard_4).
  - The four messagetables tests.
- **postmirror_test FAILED**: 9 of 12 traces passed in 14-15 s each. trace_1 and trace_2 gave up at replay_test.go:530, and trace_3 at :554, all at the binary's deadline. I take this as the copy's cost, not the node, since a fresh Job failed the same way. The fix is "A batch that reads fewer rows…" under Files changed, and round 5 checks it.
- **api_release_one parts**: TIMEOUT or FAILED again at their 60 s deadline. The failing tests give up "collateral" after the binary's deadline: TestAnUnknownSessionIsQueuedForAMessageRoutePostAndNotForAnIssueComment/an_issue_message, TestReleaseOneWritesNoMessage and TestReleaseOneTakesWhatEachGuardSkipLeaves. The copy's cost per test may add to this; round 5 shows whether the cheaper batch helps.
- api_test_shard_4 and _5 fail only in `database_skips_check`, because the filter leaves out each shard's expected skip.
- In the pod (`merge2/copypass-pod-api.log`, exit 0), before the pause: PASS TestEachMessageRouteAnswersInItsShapeFromComments (46.03s), TestTheMessageReplyRoutesOnADirectPostCheckTheSessionRule (41.51s), and TestACarriedBaseMessageToAnUnknownSessionIsQueued (both subtests: 4.46s and 14.31s).

## Round 5

- My first ctl5 launch passed each control's filter as `^$`, because a shell argument was missing. The four ctl5 runs (…-2800, -c63b, -fee3, -3f9d) ran no test ("no tests to run") and do not count. The launch of green5 did not start then.
- After the pause I relaunched:
  - **green5** (run 20261224T122949Z-73716c980e11-d694, `copypass-labels5.txt`, 72 labels, `copypass-filter5.txt`, patch `copypass-main.patch` with the cheaper batch): `build exit=0`.
    - All 78 named tests pass, each with its own `--- PASS` line.
    - The replay passes: `--- PASS: TestTheMirrorAgreesWithItsModel (6.56s)`, with traces at 2.5 s and 0.3 s. In round 4 they took 14 s.
    - The 16 ported api tests pass in their release-one parts, for example TestEachMessageRouteAnswersInItsShapeFromComments (4.04s), TestTheMessageReplyRoutesOnADirectPostCheckTheSessionRule (13.92s) and TestACarriedBaseMessageToAnUnknownSessionIsQueued.
    - Failing labels:
      - api_release_one_agent_lists_and_side_questions_test and _direct_post_delivery_test fail only on TestReleaseOneTakesWhatEachGuardSkipLeaves and TestABaseSenderTakesNoReleaseOneAttempt ("the base at a8f01faa… carries no guard"). They fail the same way at 73716c98 with no patch.
      - api_test_shard_4/5/7/8 fail only in `database_skips_check` ("EXPECTED_SKIPS names … which the report does not hold"), because the filter leaves out each shard's expected skip.
  - ctl6, the four store controls with their filters, as main patch plus control:
    - hold (run 20261224T123320Z-73716c980e11-90d3, store_test_shard_19): `--- FAIL: TestACopyBatchHoldsNoBaseRowPastItsCommit` moved_posts_copy_test.go:737 "the probe's edit of the message the first batch copied: ERROR: canceling statement due to lock timeout (SQLSTATE 55P03)".
    - sizing (run …-a66e, store_test_shard_13): `--- FAIL: TestTheCopyBatchSizeFollowsItsHold` :43 "a slow batch near the floor halves only to it: after 400 rows held 2s the next batch is 200 rows, want 312"; :49 "a run of slow batches went to 156 rows, below the floor 312".
    - retry (run 20261224T123319Z-73716c980e11-8896, store_test_shard_20): `--- FAIL: TestACopyBatchRetriesALockCycle` :810 "a batch … met a held lock 1 times: run a batch of step comments …: (SQLSTATE 55P03)".
    - runners (run …-d796, store_test_shard_21): `--- FAIL: TestTwoCopyRunnersTakeDifferentBatches` :921 "the second runner: a batch … met a held lock 10 times: read the record …: (SQLSTATE 55P03)".
- **api release-one parts at 73716c98 with no patch** (run 20261224T122949Z-73716c980e11-ae46, the acceptances_and_answer_routes and direct_post_delivery parts): both FAILED in the same way as with my patch.
  - Template builds timed out: "prepare template database … apply migration 20261220000107 … context deadline exceeded", and message_routes_from_comments_test.go:1275 "… context deadline exceeded".
  - "the base at a8f01faa… carries no guard".
  - TestEachMessageRouteAnswersInItsShapeFromComments, TestEachAnswerRouteOfADirectPostChecksTheSessionRule and TestACarriedBaseMessageToAnUnknownSessionIsQueued/the_copy_carries… fail there too.
  - So these parts fail on this Job without the copy change. The three ported api tests pass in the pod (round 4 above).

## Plan v280 and v282 items (in the working copy; pod runs through `slot.sh`)

- **TestACopyRunResumesWhereItStopped** (new, store/moved_posts_copy_test.go).
  - A run with BatchRows 1 stops after the first batch of the messages' comments. A second run must carry `order[1:]` in order: its first AfterBatch sees the second post (read from the record's cursor). An audit trigger counts comment inserts: each remaining post once, the first post none. The copy then runs to its end and every pair compares equal.
  - Pod green: `--- PASS (37.57s)`, log `copypass-pod-v280.log`.
  - Control `controls/copypass-resume.control.diff` (a run resets the cursor at its start): `--- FAIL` moved_posts_copy_test.go:1022 "the second run's first batch carried ["45fb…"], want the step's second post 6db2…: it did not resume past 45fb…" (log `copypass-pod-v280-controls.log`).
- **TestTheCopyIsDoneOnlyAfterItsLastBatch** (new). `done` must read false after each of the run's batches, the last step's last included; the run must end on the last step; the queue must hold texts. After `docs.DrainCopiedBlockTexts` and `store.MarkMovedPostsCopyDone`, `done` reads true.
  - Pod green: `--- PASS (35.90s)`.
  - Control `copypass-done.control.diff` (the last batch writes done = (step = 'ended')): `--- FAIL` :1065 "after batch 285 of the run, of step refs_store_forms_owed_dropped, the copy reads done…" and :1079.
- **readiness_test.go**:
  - TestReadinessNamesEachIncompletePrerequisite gains two rows. "moved posts copy record absent" drops the table. "moved posts copy past its last batch and not marked" resets the record and runs `store.CopyMovedPosts` with no mark. Both expect "pass moved-posts-copy".
  - TestReadinessNamesEveryMissingPrerequisiteAtOnce now expects "pass moved-posts-copy". The readiness check (readiness.go) already reported it, and no earlier round ran this package.
  - Pod: `ok … readiness 48.092s`.
  - Under the done control: `--- FAIL: TestReadinessNamesEachIncompletePrerequisite` readiness_test.go:88 "readiness = true, missing []; want false, missing ["pass moved-posts-copy"]".
- **TestTwoCopyRunnersTakeDifferentBatches, second control.**
  - The record read without `for update` (`copypass-runners2.control.diff`) first passed the test: the copy's writes are idempotent, so a batch copied twice changed no row.
  - So the test's trigger now also records each comment a batch offers to insert, inside the batch's transaction, and the test asserts that no id is offered twice.
  - Pod green: `ok … 41.181s`. Control: `--- FAIL` moved_posts_copy_test.go:948 "committed batches offered the comments ["730e…"] twice: two runners took one batch" (log `copypass-pod-runners2.log`).
- **TestAStepOffBootRunsTheCopyPassBeforeItListens** (new, cmd/dispatch/migrate_test.go; it can run on a Job only).
  - The base leaves a message on REL-1. A trigger pauses the step-off boot's copy at its first comment. While it holds: no comment exists, no listening line is logged, and a GET /livez gets no answer in 2 s.
  - After release: the process is healthy, the comment exists, and `done` reads true.
  - Control `copypass-stepoff.control.diff`: the copy pass runs in a goroutine and the boot listens.
- **v282: TestEachMessageShapeIsCarriedIntoItsComment** (store/moved_posts_carry_test.go). After the copy, each direct post (no issue) holds refs_grammar_owed and refs_forms_owed rows on the comment side, plus block_grammar_owed where its body holds `#b-`, and none on the message side. A direct post the base writes after the copy, which the mirror carries, gets the same check.
  - Red first, with the guard fix reverted (`controls/copypass-directqueues.control.diff`, which removes TwoBuildRowsFix2's exception in 20261223091101): `--- FAIL` moved_posts_carry_test.go:95 "the copied direct post 0ff4…: refs_grammar_owed holds a comment-side row false…, want true and false", for every direct post, and for the post written after the copy.
  - Green with the fix: `ok … 17.026s` (log `copypass-pod-directqueues.log`).
- **v280 point 5, the sizing words:** they match: target 500 ms; start = ceiling = measured size; halve over the target, never below the floor (max(measured/16, 1)); grow at most ×2 under half the target; BatchRows fixes the size; each step logs its batch count, smallest and largest size and longest hold.
- **Round 6 Jobs** (patch `copypass-main6.patch`: 102 files, leak-check 0, applies at 73716c98).
  - It includes TwoBuildRowsFix2's 20261223091101 fix, because the carry test's new assertion needs it. That file is not in my commit list.
  - green6 runs `copypass-labels6.txt` with `copypass-filter6.txt`. The labels come from shards.py with the race tag, leaving out CensusProjection's uncommitted store_census_moved_test.go: store_test_shard_12/21/22/23, readiness_test, dispatch_test_shard_17/18.
    - Run 20261224T130217Z-73716c980e11-45fd, `build exit=0`. Passed:
      - TestACopyRunResumesWhereItStopped (24.87s, shard_22)
      - TestTheCopyIsDoneOnlyAfterItsLastBatch (26.34s, shard_23)
      - TestTwoCopyRunnersTakeDifferentBatches (47.29s, shard_21)
      - TestEachMessageShapeIsCarriedIntoItsComment (26.77s, shard_12)
      - TestReadinessNamesEachIncompletePrerequisite, all rows
      - TestReadinessNamesEveryMissingPrerequisiteAtOnce (0.31s)
      - TestTheMigrateStepDrainsTheCopiedBlockTexts (8.67s, dispatch_test_shard_17)
    - TestAStepOffBootRunsTheCopyPassBeforeItListens failed in the same wrong way as its control (below), and I fixed the test.
  - ctl7 runs the resume, done, runners2, stepoff and directqueues controls, each with `controls/copypass-<v>.job6.patch`. Results:
    - resume (run 20261224T130217Z-73716c980e11-a7d8, store_test_shard_22): `--- FAIL: TestACopyRunResumesWhereItStopped` :1033 "the second run's first batch carried ["62c3…"], want the step's second post ef00…: it did not resume past 62c3…".
    - done (run …-88fe): store_test_shard_23 `--- FAIL: TestTheCopyIsDoneOnlyAfterItsLastBatch` :1076 "after batch 285 of the run, of step refs_store_forms_owed_dropped, the copy reads done…" and :1090. readiness_test `--- FAIL: TestReadinessNamesEachIncompletePrerequisite/moved_posts_copy_past_its_last_batch_and_not_marked`, readiness_test.go:88 "readiness = true, missing []; want false, missing ["pass moved-posts-copy"]". Every other row passed.
    - runners2 (run …-f440, store_test_shard_21): `--- FAIL: TestTwoCopyRunnersTakeDifferentBatches` :948 "committed batches offered the comments ["e356…"] twice: two runners took one batch".
    - directqueues (run …-e309, store_test_shard_12): `--- FAIL: TestEachMessageShapeIsCarriedIntoItsComment` (30 lines at moved_posts_carry_test.go:95).
    - stepoff (run …-933b, dispatch_test_shard_18) failed for the wrong reason. The test's wait for the pause gave up at the 4m21s bound (migrate_test.go:689). The test held the pause in an open transaction, whose snapshot a concurrent index build of the boot's migrations waits out, so the boot never reached the copy. The test now holds the pause with `pg_advisory_lock` on a connection of its own, with no transaction open, and fails at once if the process exits first. I am running it again on a Job, green and control (round 7, patch `copypass-main7.patch`).
    - The first rerun (run 20261224T133407Z-73716c980e11-64a8, patch `copypass-main7.patch`) did not build. The working copy's projectionwrites.go now carries CensusProjection's CommentsRowWriters entry, which needs their summarise.go change, and nogo refused the build. `copypass-main7b.patch` keeps my own version of that file.
    - **Round 7**, patch `copypass-main7b.patch`, dispatch_test_shard_18:
      - Green (run 20261224T140144Z-73716c980e11-7643): `--- PASS: TestAStepOffBootRunsTheCopyPassBeforeItListens (4.82s)`.
      - Control (run …-9c0c, `controls/copypass-stepoff.job7b.patch`): `--- FAIL` migrate_test.go:709 "a request reached the step-off process (status 204) while the copy held and the base's message had no comment"; :712 "the step-off process listened while its copy held"; :720 and :723.

## Commit list

- `merge2/copypass-paths.txt` (101 paths).
- Leave out TwoBuildRowsFix2's 20261223091101. My Job patches carried it only because the carry test's new assertion needs it.
- At commit, take projectionwrites.go from the working copy with CensusProjection's summarise.go (Main's note).
- Several files on my list now also hold other workers' uncommitted lines: TextsLease's in docs/moved_block_texts.go, store/README.md, cmd/dispatch/dropped_schema_test.go and cmd/dispatch/migrate.go, and CensusProjection's in projectionwrites.go. My Job runs did not cover TextsLease's lines.

## Twobuild patch

`merge2/copy-pass-twobuild.patch` applies with `git apply --check` to the working copy; leak-check exit 0. It contains:
- row 19 on the batched copy;
- the roll comment;
- the texts row's comment;
- `storetest.CopyMovedPosts(t, roll.database)` after the four `roll.database.Migrate` sites.

## For Main and the architect

- The copy writes comments with no graph node and no owner lock. The plan accepts this; the deleted migrations did the same.
  - Its comment inserts stand at package level. projectionwrites and itemwriters judge functions only, so neither rule sees them.
  - Only owedQueueSteps, a function, is in their registers.
- Store README "Rolling releases" (handover item 5) is not updated; it was not in my list.
- A batch that reads fewer rows than its size now ends its step, and its three settings take one round trip. This changes production behaviour, done so that the mirror replay fits its 60 s deadline under race.
  - The safety argument is the one the copy already rests on: a source row written after a batch's snapshot was written after the arm, so the mirror carries it.
  - CopyPassMeasure's measurements predate this change. Each step now runs one batch fewer.
- The api release-one parts are near their 60 s deadline on these Jobs. At 73716c98 with no patch (run …-ae46) they time out building their template, and two tests fail on the Job's base ("the base at a8f01faa… carries no guard"). In green5 the 16 ported api tests passed; only those two base tests failed.
- A filtered api_test shard always fails its `database_skips_check`, because the filter leaves out each shard's expected skip. That label's PASSED or FAILED says nothing; read each test's own line.
- A test's shard is its position in the declared list modulo the shard count (rules_go generate_test_main.go:151), with the race tag on. It is not fnv32a. `/legion/scratch/tmp/tmp.8EqN3TMIIu/shards.py` places tests that way, with `GOTAGS=race` and `EXCLUDE=<other workers' new test files>`.
