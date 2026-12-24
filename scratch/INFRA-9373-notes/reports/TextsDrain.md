# TextsDrain: release 1's migrate step drains the copy's block-text queue (phase 1, set-based; phase 2, the two-build row)

Status: DONE_WITH_CONCERNS.

Done:
- The production change follows the architect's set-based shape (envoy 760598e4).
- The docs unit test passes in the pod and fails under both of its controls.
- The pod remeasure is done: 34,551 posts in 12.6 s.
- The operator docs and the changelog fragment are written.

Concerns:
1. The migrate_test row has not run, because package main cannot be compiled in the pod.
2. Migration `20261223091206_comment_block_state_copy` hit its 5-minute statement timeout at the expert-press size (see Finding).
3. The Cloud SQL time is an estimate.

Decisions: dispatch://INFRA-9373/comment/4697e6f3-3a8a-4115-ade5-f5f67befe07b (the drain itself), Main's staged shape, and the architect's set-based batch (envoy 760598e4: no longer budget, no parallel workers, one transaction per 200-post batch).

## Design

`packages/envoy/internal/dispatch/docs/moved_block_texts.go`

The texts arm's per-post path (`drainMovedBlockTexts`, `drainMovedPosts`, `drainMovedPostTexts`) is byte for byte what it was. `jj diff` of the file shows no removed line; the file only gains the `log/slog` import and the code below. The step shares `movedBlockTexts` (text by hash), `movedTextBlock` and `movedTextsBatch` with the arm.

New:
- `copiedRevision = 1`.
- `selectCopiedTexts`: one query for all of a batch's posts. For each post it reads the revision-1 row, whether the post is deleted, the listed blocks, and the body the revision was indexed from. The body is found by its sha256 among the current body and the post's `post_body_history`, and is null where none matches.
- `DrainCopiedBlockTexts(ctx, pool) (drained int, err error)` loops over batches with a keyset cursor (`comment_id > after`, starting at the nil uuid). It stops at the first error, the context's included, and returns that error with the count drained so far.
- `drainCopiedBatch`: one transaction per batch of up to 200 posts. Its statements are the same however many posts the batch holds:
  1. `begin`
  2. list the next 200 posts with a revision-1 row, in id order
  3. `refs.LockCommentOwners(tx, posts)`, the arm's own lock mechanism, for all of them. It takes three statements: read the owners; `owner_lock('exclusive', …)`, which locks all the owners in one call in hash order, the order every owner lock takes, so it cannot deadlock against the arm or a base edit; and `select … for no key update order by id` on the rows of ownerless posts.
  4. `selectCopiedTexts`
  5. split each body with `itemblocks.Split` in Go and choose each block's text by hash
  6. one pipelined batch: one multi-row insert of every text (`unnest`, `on conflict … do update`) and one delete of the revision-1 rows it read
  7. `commit`

  A deleted post's row is deleted with no text, as the arm does. A row whose body matches nothing is deleted with no text and logged at WARN. A later revision, which a base edit queues, stays for the arm.
- No lease: an arm draining the same post waits for the post's owner lock, then finds the row gone.

`packages/envoy/cmd/dispatch/migrate.go`
- `migrateRelease` calls `drainCopiedBlockTexts(ctx, database)` right after `ensureMovedCommentVectorPartitions`.
- `drainCopiedBlockTexts` runs the drain under `context.WithTimeout(ctx, copiedBlockTextsBudget)`. On an error or when the budget runs out it logs `dispatch: record the block texts the copy queued; the block-index pass records the ones left` with the count drained and the error, and the step goes on. The block-index pass's texts arm records what is left.
- `copiedBlockTextsBudget = 5 * time.Minute`. The architect kept it. Its why-comment now cites the 13-second pod measurement: the budget stays far above it so a larger project or a slower server still drains, while it takes a bounded share of the migrate Job's 1,800-second deadline.

## Measurement: pod, local Postgres 127.0.0.1:5433

The posts are seeded as 34,551 comments on 500 issues, each with a revision-1 row as the copy writes it: 5 blocks each, hashes from `itemblocks.Split`, 172,755 listed blocks. The throwaway test is deleted from the workspace; its source is `/legion/scratch/tmp/impl/merge2/texts-drain-measure_test.go.txt`.

| | posts | drain | batches | per batch | per post | left | texts |
|---|---|---|---|---|---|---|---|
| pod, set-based (this round) | 34,551 | **12.58 s** | 173 | 72.7 ms | 0.36 ms | 0 | 172,755 |
| pod, set-based | 500 | 0.19 s | 3 | 61.8 ms | 0.37 ms | 0 | 2,500 |
| pod, per post (round 1) | 34,551 | 141.6 s | – | – | 4.1 ms | 0 | 172,755 |

Logs: `texts-drain-measure-batch-34551.log` and `texts-drain-measure-batch-500.log` for this round, and `texts-drain-measure-seeded-queue-34551.log` for round 1.

Round trips per full batch: **8**. The tracer recorded 7 statements per full batch: `begin`, the list, the owners read, `owner_lock`, the ownerless row lock, `selectCopiedTexts`, `commit`. The pipelined insert-and-delete batch is one more round trip; pgx's query tracer does not record it. The empty listing after the last batch is 3 more (`begin`, the list, `rollback`). For 34,551 posts that is 173 × 8 + 3 = 1,387 round trips.

Cloud SQL estimate at about 1 ms a round trip, same region [INFERENCE: assumes Cloud SQL's server work per batch matches the pod's]: 12.6 s + 1,387 × 1 ms ≈ **14 s**, about 81 ms a batch. The 5-minute budget is about 20 times that.

While a batch runs, base writers of its posts' issues wait for that batch's owner locks: about 73 ms a batch in the pod, on up to 200 issues.

## Finding (outside my scope; no migration changed; sent to Main earlier)

Seeding 34,551 base-indexed issue posts of 5 blocks each through `storetest.IndexBaseMessage`, then running `database.Migrate`, failed: `apply migration 20261223091206: … comment_block_state_copy.up.sql: ERROR: canceling statement due to statement timeout (SQLSTATE 57014)`, which is pgmigrate's 5-minute limit (`texts-drain-measure-copy-migration-34551.log`). At 500 posts all migrations took 1.9 s.

Suspected cause, not verified: the correlated `(select jsonb_agg(...) from changed k where k.message_id = p.message_id)` rescans the materialized `changed` CTE once per post, so the work grows as posts × blocks.

## Documentation

- `docs/site/src/content/docs/dispatch/server/backfills.md`: after the texts arm's paragraph (lines 175–178), four new lines. They say that `envoy-dispatch migrate` records the copy's revision 1 right after the migrations, for at most 5 minutes, 200 posts a transaction under all their owner locks with one read, one insert and one delete; that a later revision stays for the arm; and that on a failure or time-out the step logs the named line and goes on while the arm records the rest.
- `docs/site/src/content/docs/dispatch/server/processes.md`: a new bullet in "Posts beside the build before this one" (lines 778–780). It says that the earlier build reads a moved post's block text by the comment's address from `comment_block_texts` alone and refuses a quote that this text does not hold. It says that the migrate step records the copied texts first, and that a post the step did not reach reads empty until the arm records it. It also says that a block an edit changes reads its last recorded text, and a block the edit adds reads empty, until the arm drains the edit's revision.
- `packages/envoy/.changes/unreleased/INFRA-9373-Added-20261224-041955.yaml`: a changie fragment (kind Added, Issue INFRA-9373) in the form `.changie.yaml` sets and the existing INFRA-9373 fragments use.
- `bun scripts/semantic-line-breaks.ts docs/site/src/content/docs/dispatch/server/backfills.md docs/site/src/content/docs/dispatch/server/processes.md`: no output, exit 0.

The processes.md bullet and the fragment say that the earlier build reads with text and takes a quote once the step has drained. The phase-2 two-build row is what will prove that on the earlier build. The read side is already in the repository's own words (`twobuild_item_blocks_test.go:137-141`, "a build before release 1 reads a comment block's text from comment_block_texts alone"). The refusal of a quote comes from the decision's text.

## Checks (on the final code)

- Docs tests, run on the final `moved_block_texts.go` (`diff` against the copy the controls were cut from: identical):
  `/legion/scratch/tmp/impl/slot.sh env GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" go -C packages/envoy test -count=1 -run '^(TestTheMigrateStepsDrainRecordsTheCopiedRevisionAlone|TestTheTextsArmFillsAMovedPostsBlockTexts|TestTheTextsArmTakesADroppedQueueAsEmpty)$' -v ./internal/dispatch/docs`
  ```
  --- PASS: TestTheTextsArmTakesADroppedQueueAsEmpty (1.23s)
  --- PASS: TestTheMigrateStepsDrainRecordsTheCopiedRevisionAlone (0.00s)
      --- PASS: TestTheMigrateStepsDrainRecordsTheCopiedRevisionAlone/its_context_ended (12.89s)
      --- PASS: TestTheMigrateStepsDrainRecordsTheCopiedRevisionAlone/drained (13.98s)
  --- PASS: TestTheTextsArmFillsAMovedPostsBlockTexts (14.49s)
  PASS
  ok  	github.com/sjawhar/envoy/internal/dispatch/docs	14.850s
  ```
- Docs controls (`patch -p1 < …`, run with `-run '^TestTheMigrateStepsDrainRecordsTheCopiedRevisionAlone$'`, then `patch -p1 -R`). Both exited 1:
  - `controls/copied_texts_drain_noop.patch` (the drain returns at once):
    ```
    its_context_ended: :387: the drain under an ended context answered 0 revisions (<nil>), want none and the context's error
    drained: :353 answered 0 revisions; :357/:360 no texts and no second section at revision 1 for …071 and …072; :364 revisions [1] of the unedited post stay queued; :367 the edited post queues [1 2]
    ```
  - `controls/copied_texts_drain_every_revision.patch` (the read and the delete take `revision >= 1`, and each text is recorded at its row's own revision):
    ```
    drained: :353: the drain answered 3 revisions (<nil>), want the two posts' revision 1
             :367: after the drain the edited post queues the revisions [] and records 1 texts at revision 2, want revision 2 left for the arm with no text
    ```
    The first version of this control kept the constant revision and failed on `ON CONFLICT DO UPDATE command cannot affect row a second time`. I rewrote it so it fails for the reason it names.
- `gofmt -l` on `migrate.go`, `migrate_test.go`, `moved_block_texts.go` and `moved_block_texts_test.go`: no output, exit 0.
- `jj diff --git <the four Go files, backfills.md, processes.md, the fragment> | grep '^+' | /opt/legion/bin/legion leak-check text diff`: exit 0.
- All three control patches apply to the final tree (`patch -p1 --dry-run`: 0 each).
- Not run, Job only: `TestTheMigrateStepDrainsTheCopiedBlockTexts` (cmd/dispatch). Expected results:
  - green: both rows pass;
  - `copied_texts_drain_not_called.patch`: the "drained" row fails; the "context ended" row passes, since it calls the helper directly;
  - `copied_texts_drain_every_revision.patch`: the "drained" row fails;
  - `copied_texts_drain_noop.patch`: both rows fail.

## Phase 2: the two-build row (written, not run; Job only)

Main committed phase 1 as e8d0705b, and its Job measured the drain at 34,551 posts in 5.76 s, 8 round trips a batch (run 20261224T044437Z-e8d0705b385d-17ea).

### Files

- New `packages/envoy/cmd/dispatch/twobuild_release_one_texts_test.go` (`//go:build twobuild_release_one`). It holds one top-level test, `TestTheBaseReadsACopiedPostsBlocksAfterTheMigrateStep`, and one helper, `releaseOneBlockCardText`.
  - `readBlockCard` and `asTreeReader` live in `twobuild_item_blocks_test.go`, which carries the `twobuild` tag. They do not compile under `twobuild_release_one`, so the helper does the same read in this file: `GET /api/v1/references?to=<ref>` with `Dispatch-Trees: 1`, answering `node.text`.
  - It edits no harness file. It calls only existing helpers: `newReleaseOneRoll`, `startBase`, `makeIssue`, `releaseOneIssueMessage`, `holdWorkerLeases`, `formsLeases`, `migrateLane`, `releaseOneCount`, `releaseOneScan`, `releaseOneCall`, `requireReleaseOneStatus`, `asReleaseOnePerson` and `requireNoOwnerlessCommentNamesAnOwnedItem`.
- `packages/envoy/cmd/dispatch/BUILD.bazel`: one line, `"TestTheBaseReadsACopiedPostsBlocksAfterTheMigrateStep"`, added at the end of `RELEASE_ONE_TWOBUILD`. Nothing else changed, for these reasons:
  - `_RELEASE_ONE_TWOBUILD_PARTS` makes the target from the name: `dispatch_twobuild_release_one_the_base_reads_a_copied_posts_blocks_after_the_migrate_step_test`. It is a `dispatch_build_test` with `size = "small"`, `timeout = "short"`, `deadline = 60`, `cpu:2` and the pinned base build, like every other part, and the target joins the `dispatch_twobuild_release_one_test` suite.
  - `dispatch_test`'s `srcs` is `glob(["*_test.go"])`, so the new file is in `dispatch_twobuild_release_one_inner` with no edit. Its deps already hold every package the file imports: docs, itemblocks, refs, testwait.
  - `dispatch_twobuild_release_one_parts_test` reads the tagged tests from `glob(["*_test.go"])` through `tagged-tests --tag twobuild_release_one` and requires each to have exactly one entry in the list. The new test is tagged and listed once.
  - No other file in the repository names `RELEASE_ONE_TWOBUILD` or a part's target (`git grep`).
- Control: `controls/copied_texts_drain_not_called.patch`, the one phase 1 wrote, which drops the `drainCopiedBlockTexts(ctx, database)` call from `migrateRelease`. It still applies to the tree.

### What the row does

1. `newReleaseOneRoll(t, false)`: the base's database alone, from the lane template. Then `dispatchSlots.reserve(t, 2)` for the two base processes.
2. The test holds the block-index and forms leases (`holdWorkerLeases`, as `writeThenStartIndexedBase` does) while the first base process starts, so that process skips its first index pass. Through that process it makes the issue (`makeIssue`, prefix `RTD`) and writes an issue message with the body `# Copied\n\nThe copied post's paragraph holds limarelease words.`
3. The test frees the leases and starts a second base process. Its first pass, at its start, indexes the post. The test waits until `message_block_state` of the post owes nothing and holds the stored body's sum.
4. `roll.migrateLane(t, roll.executable)`: this tree's `envoy-dispatch migrate` runs while both base processes serve, and no release-1 process ever starts, so no texts arm runs. The row logs `phase=head migration elapsed=…`.
5. It asserts, with `t.Errorf` so every failure shows:
   - `comment_block_texts_owed` holds no row of the post;
   - the base's block card of the paragraph's block holds `itemblocks.Split(body)[1].Text`. The block is position 1 in `comment_blocks`, and the card is read through the base by the comment's address, `refs.ItemBlockRef(refs.ItemComment, &issue, "", "", post, block)`, as the dashboard reads it;
   - the base answers 201 to `POST /api/v1/issues/{key}/comments` with `reply_to` set to the post, `reply_to_block` to the block and `quote` to `"limarelease words"`.
6. It ends with `requireNoOwnerlessCommentNamesAnOwnedItem`, as each release-one part does.

### Why the control fails it

At the pinned base, a8f01faa:
- `refs.CurrentItemBlockText` reads a comment block's text from `comment_block_texts` alone and answers `''` where nothing is recorded (`refs/item_block_nodes.go:172`).
- The references route sets the card's `node.Text` from it (`api/references.go:771`).
- `planReplyBlock` checks the quote against it and refuses a quote it does not hold (`api/reply_blocks.go:92-126`, `TargetNotFound`).

So with the drain skipped, the post's revision-1 row stays queued, the card's text is `""`, and the quoted reply is refused: three `t.Errorf` lines, and no wait runs out first.

### Checks

- `gofmt -l packages/envoy/cmd/dispatch/twobuild_release_one_texts_test.go`: no output, exit 0.
- `jj diff --git packages/envoy/cmd/dispatch/twobuild_release_one_texts_test.go packages/envoy/cmd/dispatch/BUILD.bazel | grep '^+' | /opt/legion/bin/legion leak-check text diff`: exit 0. `jj diff --stat` of the two: `BUILD.bazel | 1 +`, `twobuild_release_one_texts_test.go | 100 +++`.
- Not run: the row and its control. Package main cannot be compiled in the pod, and the row needs a build Job. Nothing type-checked the file; I checked each call against its helper's signature by reading the source.
- Time: not measured. [INFERENCE] From the phase times the rows logged on Jobs (`jobs-rows`: base migration and first boot 2–5 s, base seed 3–4 s, base shutdown and head migration 5–6 s, base boot 0.5–1 s each), the row should take about 20–30 s: the lane template, two base boots, one index pass, one head `migrate`, three reads. That is under the 45 s target, but only the Job measures it.

## Departures and open points

- The brief names the copy migration `20261221163206`. In this tree it is `20261223091206`.
- Only `envoy-dispatch migrate` drains. A step-off boot does not, as Main's shape names `migrateRelease` alone.
- A batch holds the owner locks of up to 200 posts' issues for its whole transaction, about 73 ms in the pod. That is the architect's shape. I report it so the Job measurement can confirm the time.
