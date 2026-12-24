# TextsLease report (INFRA-9373, decision 9bc88f02)

Status: DONE_WITH_CONCERNS (concerns at the end). Summary: docs 38/38 named tests PASS on final edits (job bg_1114), duty 3/3 PASS (job after the duty change), both controls red as predicted (bg_1111).

## What changed

The texts arm (`drainMovedBlockTexts`) and the copy of the moved posts' windows (`copyMovedEmbeddings`) left `ReconcileBlockIndex` and became the moved posts' tick (`docs.Service.ReconcileMovedPosts`), run under the new lease `moved-posts` (`docs.MovedPostsLease`), which only release-1 processes take. The rest of the block-index tick stays under `block-index`.

Design: the block-index loop runs both ticks on its one goroutine and its one lease-pool connection (new `duty.RunLeasedPassesAfterEach{To,On}`, each pass with its own lease, period and due time; `RunLeasedAfterEachPassOn` is now its one-pass case). So `store.LeasePoolSize` stays 38 and `ConnectionsPerProcess` stays 130: no deployment or infra change. Cost: when the same process is in a long block-index tick, its own moved posts' tick waits for that tick to end (another release-1 process can take `moved-posts` meanwhile). The bound is one interval plus one block-index tick of that process, not one interval flat. A separate goroutine would make it one interval flat but needs a 39th lease connection (ConnectionsPerProcess 131, infra `dispatchConnectionsPerPod`, test Postgres `max_connections`), as the forms drain's lease did; I chose not to.

Lease naming and registration follow `refs-forms-result` (`docs.RefsFormsLease`, a release's own lease the build before does not take): exported const in docs, listed in the lease inventory in `store/pool.go`'s `LeasePoolSize` comment, and in the lease row `TestALeasedLoopsPassesNeverOverlapAcrossBothProcesses` (cmd/dispatch/multiprocess_test.go, "Five of the sixteen leases", unobserved list).

Logs: a moved posts' tick logs `msg="dispatch: moved posts" block_texts=<n> full=<bool>` when it recorded a revision or its fullness changed; `block_texts` left the `dispatch: block index` line. The arms' error/WARN lines now start `dispatch: moved posts` (they were `dispatch: block index ...`). migrate's drain line now ends `the moved posts' tick records the ones left`.

## Step 1: where the safety test runs, and why

In-process docs test, not a two-build row. `git diff a8f01faa @ -- packages/envoy/internal/dispatch/docs/block_index.go` shows this tree's pass is not the base's for these rows: the base's pass indexes the message side (`OwedItemBlocks` lists `message_block_state`, `windowItemKinds` holds `ItemMessage`, counts include `message_block_state`), which this tree removed. So this tree's `ReconcileBlockIndex` cannot stand in for the base. But what the base's pass does to a moved post is: under the post's issue owner lock (`refs.IndexOwedItemBlocks` -> `readSourceUnderOwner` at a8f01faa), index the message's body, then its window arm writes the message's windows. `storetest.IndexBaseMessage` and `storetest.WindowBaseMessage` write exactly those rows by SQL (the helpers the other moved-post tests use), and the mirror triggers that turn them into the comment side's revision and queue row are this tree's migrations, the same in both cases. In-process, the test can hold the base's index transaction open after it took the lock and queued its revision, start the arm, see it wait on the owner lock, then commit. A two-build row cannot stop the pinned binary's pass at that point, so it could not put the arm inside it, and its control could not fail on demand. No two-build target was added, so no time was measured against `dispatch_twobuild_same_test`.

## Tests added

- `docs.TestTheTextsArmBesideTheBasesIndexOfAMovedPost` (moved_block_texts_test.go): post P gets the base's index (owner lock, then `IndexBaseMessage`, kept open, revision 2 queued uncommitted) and the texts arm at once; the arm waits on the owner lock (pg_stat_activity, `%owner_lock%`); commit; base window write. Post Q, same body and edit, gets the base's pass then the arm, each alone. Asserts: no queued revision of P; each current block's text recorded at its `changed_revision` equals `itemblocks.Split(body)`'s (read from `comment_block_texts` directly, since `refs.ItemBlockAt` falls back to the body); P's block state, owed marks (`owed_at`, `windows_owed_at` on both sides), comment blocks and both sides' windows equal Q's.
- `docs.TestTheTextsArmRunsWhileAnotherBuildServesTheBlockIndexLease` (moved_block_texts_test.go): every `block-index` period of the next hour recorded served in `duty_passes` (as a release-before process that comes first leaves it); `RunBlockIndexReconciliation` started for real; within one interval (30 s) the moved post's queued revision 1 is recorded, while `block-index` logged skips and no run. This is the in-process red/green of the lease change itself.
- `duty.TestRunLeasedPassesAfterEachTicksEachPassAtItsOwnWait` (ticker_test.go): two passes on one loop, the first's period served elsewhere; the second runs at start and then `step` after each of its passes with that period; the first never runs.

## Red / green / control

All in the pod through `/legion/scratch/tmp/impl/slot.sh`, `DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"`. Run ids are the pod's job ids; logs kept under /legion/scratch/tmp/impl/merge2/.

Red (before the production change, tests added; job bg_1099):
```
--- PASS: TestTheTextsArmBesideTheBasesIndexOfAMovedPost (8.87s)
    moved_block_texts_test.go:437: 30s after the loop started, with every block-index period served by another build, the revisions [1] of the moved post stay queued
--- FAIL: TestTheTextsArmRunsWhileAnotherBuildServesTheBlockIndexLease (38.73s)
FAIL	github.com/sjawhar/envoy/internal/dispatch/docs	39.088s
```
(The safety test is green before the change by design: the owner lock was already in the arm; its control below is its red.)

Controls (job bg_1111, log textslease-control.log), both in one compile, each touching only its own test's path:
- Control A: `refs.LockCommentOwners` removed from `drainMovedPostTexts`.
- Control B: the moved posts' pass put back under `BlockIndexLease`.
```
    moved_block_texts_test.go:635: after the base's index and the arm ran at once the revisions [2] of 00000000-0000-4000-8000-000000000091 stay queued, want none
    moved_block_texts_test.go:645: block 3 of 00000000-0000-4000-8000-000000000091 records <nil> at the revision that last changed it, want its body's split's "The second section, edited on the base."
--- FAIL: TestTheTextsArmBesideTheBasesIndexOfAMovedPost (17.65s)
    moved_block_texts_test.go:447: 30s after the loop started, with every block-index period served by another build, the revisions [1] of the moved post stay queued
--- FAIL: TestTheTextsArmRunsWhileAnotherBuildServesTheBlockIndexLease (47.19s)
FAIL	github.com/sjawhar/envoy/internal/dispatch/docs	47.873s
```
Both edits were then restored; the edit tool's content hashes of both files came back to the pre-control values (moved_block_texts.go #E2AB, block_index.go #CDBD).

Green, final edits:
Duty, after the duty change (the duty package is unchanged since):
```
/legion/scratch/tmp/impl/slot.sh env GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" go -C packages/envoy test -count=1 -v -run '^(TestRunLeasedPassesAfterEachTicksEachPassAtItsOwnWait|TestRunLeasedAfterEachPassTicksAtStartAndThenAtTheWaitEachPassAsksFor|TestRunLeasedAfterEachPassOnANilClockTicksOnTheWallClock)$' ./internal/dispatch/duty
--- PASS: TestRunLeasedAfterEachPassOnANilClockTicksOnTheWallClock (0.00s)
--- PASS: TestRunLeasedPassesAfterEachTicksEachPassAtItsOwnWait (1.02s)
--- PASS: TestRunLeasedAfterEachPassTicksAtStartAndThenAtTheWaitEachPassAsksFor (1.04s)
ok  	github.com/sjawhar/envoy/internal/dispatch/duty	1.405s
```
Docs, final edits (job bg_1114, log /legion/scratch/tmp/impl/merge2/textslease-final.log): the block-index tick's tests (block_index_test.go, block_index_writers_test.go, block_index_backlog_test.go), the moved-post tests (moved_owed_test.go, moved_embeddings_copy_test.go) and the texts-arm tests, 38 names in one `-run` anchored list:
```
--- PASS: TestTheTextsArmBesideTheBasesIndexOfAMovedPost (11.33s)
--- PASS: TestTheTextsArmRunsWhileAnotherBuildServesTheBlockIndexLease (11.76s)
--- PASS: TestTheTextsArmFillsAMovedPostsBlockTexts (13.69s)
--- PASS: TestTheTextsArmTakesADroppedQueueAsEmpty (5.26s)
--- PASS: TestTheMigrateStepsDrainRecordsTheCopiedRevisionAlone (0.00s)
--- PASS: TestTheTickWindowsNoMovedOwner (18.70s)
--- PASS: TestEachMovedPostIsIndexedOnce (19.59s)
--- PASS: TestTheEmbeddingsCopyEndsAndTheGateReadsIt (13.07s)
--- PASS: TestTheEmbeddingsCopyHoldsAtMostOneBatchOfKeys (12.73s)
--- PASS: TestTheEmbeddingsCopySkipsAnOwnerAWriterHolds (18.80s)
--- PASS: TestTheKeyTriggersWaitForAHeldBatch (19.07s)
--- PASS: TestTheVectorPassBringsBackNoRemovedWindow (19.29s)
--- PASS: TestAWindowWriteRacingABatchKeepsNoDroppedWindow (20.55s)
--- PASS: TestBlockIndexIndexesAnOwedDocument (6.63s)
--- PASS: TestTheBlockIndexArmsWaitForTheDocumentsOwnerLockHoldingNoTransactionID (11.50s)
--- PASS: TestTheBlockIndexTickReportsTheBacklogAndTheAgeOfItsOldestDocument (7.17s)
... (all 38 `--- PASS`, none FAIL; full list in the log)
ok  	github.com/sjawhar/envoy/internal/dispatch/docs	67.393s
```
An earlier green run (bg_1106) failed `TestTheTickWindowsNoMovedOwner` ("one tick after the migrations left the moved post's comment windows [] with a vector"): the row read the window copy after a block-index tick alone, and the copy moved to the moved posts' tick. The row now runs one tick of each (moved_owed_test.go); it passes above.

API, the test that runs the real `RunBlockIndexReconciliation` loop (job bg_1116; it also compiles the api test binary, `release_one_statements_test.go` included):
```
/legion/scratch/tmp/impl/slot.sh env GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" go -C packages/envoy test -count=1 -v -run '^(TestTheBlockIndexAfterTheBootRepairIndexesAClosedIssuesDocument)$' ./internal/dispatch/api
--- PASS: TestTheBlockIndexAfterTheBootRepairIndexesAClosedIssuesDocument (1.22s)
ok  	github.com/sjawhar/envoy/internal/dispatch/api	1.627s
```

## Using the change

- The lease test runs the real loop (`RunBlockIndexReconciliation` with a real lease pool) as a server does, with the base serving `block-index`: the moved post's revision drained in about 9 s of a 30 s bound, `block-index` skipped every tick.
- Wrong input: `TestTheTextsArmTakesADroppedQueueAsEmpty` now drives `ReconcileMovedPosts` with the texts queue dropped between the catalog read and the queue read: no error, no text, one statement naming the queue (PASS above).

## Files changed (each line I changed in a file another worker also edits is listed)

- packages/envoy/internal/dispatch/duty/ticker.go: `LeasedPass`, `RunLeasedPassesAfterEachTo`, `RunLeasedPassesAfterEachOn`; `RunLeasedAfterEachPassOn` calls it with one pass.
- packages/envoy/internal/dispatch/duty/ticker_test.go: the duty test above.
- packages/envoy/internal/dispatch/docs/block_index.go: `MovedPostsLease`, `MovedPostsTick`, `ReconcileMovedPosts`, `movedPostsTick`; loop runs both leases; `BlockTexts` and the two arms out of `BlockIndexTick`/`ReconcileBlockIndex` and their docs; comment at old :121-128 rewritten so it is true (MovedPostsLease: only this build, that process does this work; BlockIndexLease: can be a release-before process, this build's block-index arms then wait for a period a process of this build serves first).
- packages/envoy/internal/dispatch/docs/moved_block_texts.go (CopyPassTests' list; Main allowed): :21-22 "never holds the moved-posts lease"; :59 "the moved posts' tick's texts arm"; :74 and :103 param `*MovedPostsTick`; :116 and :204 log text `dispatch: moved posts ...`; :275-276 dropped "and only in a tick a release-1 process wins". No other line.
- packages/envoy/internal/dispatch/docs/moved_block_texts_test.go: helper `reconcileMovedPosts`; existing texts-arm tests drive `ReconcileMovedPosts` in place of `ReconcileBlockIndex`; two tests and their helpers added; imports `fmt`, `testwait`.
- packages/envoy/internal/dispatch/docs/moved_owed_test.go: `TestTheTickWindowsNoMovedOwner` runs one moved posts' tick after the block-index tick (the copy moved there); its doc says so.
- packages/envoy/internal/dispatch/docs/moved_embeddings_copy.go: comments at :22-24 and :121 name the moved posts' tick and lease.
- packages/envoy/internal/dispatch/store/pool.go: lease inventory "Thirty-one names", "under fifteen names", `moved-posts` entry, woken loops bring names "to eighteen".
- packages/envoy/internal/dispatch/store/README.md (CopyPassTests' list; Main allowed): old :625 split into :625-626 (why a background pass; the two arms run in the moved posts' tick under `moved-posts`). :633 left as is (true of the same tick).
- packages/envoy/internal/dispatch/api/release_one_statements_test.go: `passEachJob` also runs `ReconcileMovedPosts` (it covered the two arms through `ReconcileBlockIndex` before).
- packages/envoy/cmd/dispatch/dropped_schema_test.go (CopyPassTests' list; Main allowed): `droppedSchemaTextsTicks` replaced by `droppedSchemaFilledTexts` (reads `msg="dispatch: moved posts"` lines with `block_texts` not 0); the row awaits a `block-index` pass and a `docs.MovedPostsLease` pass; the "logged no block index tick" check dropped (the awaited `moved-posts` pass record is the proof the tick ran).
- packages/envoy/cmd/dispatch/migrate.go (CopyPassTests' list; Main allowed): :166-167 "in the moved posts' tick"; :178 log text.
- packages/envoy/cmd/dispatch/multiprocess_test.go: lease row counts and `moved-posts` in the unobserved list.
- packages/envoy/cmd/dispatch/startup_store_loops.go: comment at the block-index loop start names the moved posts' tick.
- packages/envoy/cmd/dispatch/block_index_lease_test.go (round 2): the helper takes and gives back both of the loop's leases.
- packages/envoy/cmd/dispatch/memory_harness_test.go (round 2): drain before start runs the moved posts' tick; the in-window guard counts its line; comments and the timeout message.
- packages/envoy/cmd/dispatch/memory_at_once_test.go, graph_cost_test.go, stale_lens_test.go (round 2): comments only ("the block-index loop's leases").
- docs/site/src/content/docs/dispatch/server/backfills.md: :169-171 (the moved posts' tick, its lease, its log line), :180 (log text), :181 ("the block-index tick's drains").
- docs/site/src/content/docs/dispatch/server/processes.md: :782 log text.
- packages/envoy/.changes/unreleased/INFRA-9373-Added-20261224-041955.yaml: log text, and the lease and its bound.

## Checks

- gofmt: `gofmt -l` over every changed Go file prints nothing (exit 0).
- Leak check: `/legion/scratch/tmp/impl/jjl -R /legion/workspaces/cybermonklabs/legion/infra-9373 diff --git --from a775b26efe6408c692c39a4ba15bcb95ba894541 --to @ <the 22 files above> | grep '^+' | /opt/legion/bin/legion leak-check text diff` -> exit 0, over 691 added lines after round 2 (they include other workers' added lines in the shared files). gofmt over the same Go files: nothing listed.

## Round 2 (Main's follow-up)

### The memory harness holds both leases

The memory harness, and every caller of the shared helper (`holdBlockIndexLease` / `tryHoldBlockIndexLease` in cmd/dispatch/block_index_lease_test.go: the memory windows, `costHoldBlockIndex` in graph_cost_test.go, `holdTheLease` in stale_lens_test.go), held only `block-index`, which before this change also held off the texts arm and the window copy. The helper now takes both of the loop's leases (`blockIndexLoopLeases`: `docs.BlockIndexLease`, `docs.MovedPostsLease`) on its one connection, one after the other, each waited out as before, and gives both back in one statement (`select bool_and(pg_advisory_unlock($1, hashtext(name))) from unnest($2::text[])`); a failed wait gives back what it took. So each caller's window again holds off every tick it held off before. Also in the harness:
- `writeOwedBlockIndex` (the drain before a measured server starts) runs one `ReconcileMovedPosts` after each `ReconcileBlockIndex`, as often as the arms ran when they were in that tick.
- The in-window guard (`blockIndexPassIn`) also counts a `msg="dispatch: moved posts"` line inside a window, since the moved posts' arms now log there and not on the block-index line.
- Comments and the two lease-timeout messages say "the block-index loop's leases" (memory_harness_test.go, memory_at_once_test.go, graph_cost_test.go, stale_lens_test.go).

### The wait TwoBuildRowsFix2's row needs (sent to Main)

In `TestABaseSettleSettlesTheComment` (twobuild_release_one_test.go), right after line 2907, add `awaitReleaseOnePassRecorded(t, roll.database, docs.MovedPostsLease, "release 1's moved posts' tick once it took the leases")`. The row's later reads cover the vector copy, which now runs in the moved posts' tick, recorded under `moved-posts` after the block-index tick in the same wake. No other row awaits a block-index pass.

### The Job

JOB_SECTION

## Not run, and for others

- TwoBuildRowsFix2 (Main relays): `holdIndex` in twobuild_release_one_index_test.go must hold `docs.MovedPostsLease` too, or `TestTheVectorPassHoldsEachOwnerKeyUntilItCommits` sees release 1's copy run while "held"; and the wait above.

## What the safety control shows, and its limit

Without the arm's owner lock, the arm does not wait for the base's open index: it drains the committed revision 1 and returns, and the base then commits revision 2, so after both the post's edited block has no recorded text and revision 2 stays queued (control A output). That revision is left for the next tick, not lost for good. By the source, the arm keys every write and delete by (post, revision), and the base's index pass makes a new revision in one transaction, so with the base's block-index pass alone a lockless arm writes no wrong text; the case where the missing lock writes a stale text is a base delete committing between the arm's read and its write (the mirror clears the post's texts and queue, then the arm writes texts back) [INFERENCE: reasoned from the mirror functions in 20261223091100_mirror_functions.up.sql:415-417, not run]. The test asserts what the decision names (texts equal the split, every revision drained, marks and windows as each alone) and its control fails on it.
