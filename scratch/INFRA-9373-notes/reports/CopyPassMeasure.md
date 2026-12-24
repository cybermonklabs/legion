> **Late result, read first.** `cp-tuned` (gs://<build-bucket>/out/legion/20261224T070847Z-73716c980e11-dcf9, PASSED) used the same patch as cp-tuned2 but landed on a much slower node. Its seed took 5m58s, against 2m09s on the fast node.
> - Copy total: 5 min 17 s. Migrate run: 5 min 45 s of 1,800 s (19%).
> - Longest base probe wait: 1.11 s on message_block_refs. No probe failed.
> - Longest batch: comments 2,070 ms at 500 (p50 517 ms, p90 1,055 ms).
> - Other longest batches: comment_mentions 1,616 ms, comment_block_state 1,492 ms, comment_blocks 1,498 ms, comment_blocks_dropped 1,322 ms, comment_deliveries 1,130 ms, owed queues up to 1,848 ms.
> - embedding_window_states: 2,740 ms with the old join.
> - comments_watermark: 99 ms per 500-row batch, still 15% of the comments step.
>
> So on this node the tuned sizes break the "about a second or less" bound. Spread between Job nodes reaches about 3x. If the bound must hold on the slowest node, halve the large steps' sizes; that is the parent's or the architect's decision. `cp7.patch` (the keyed window-state fix, the final constants and no validations) is built and compile-checked, ready for item 1 below.
>
> `cp-final` (gs://<build-bucket>/out/legion/20261224T071913Z-73716c980e11-3443, PASSED) ran the final constants, with embedding_window_states at 2500 and the old join. It landed on the slowest node seen: the seed took 8m30s, about 4x the fast node, and close to the 9m04s of the node MigrationScale measured on.
> - Copy total: 7 min 12 s. Migrate run: 7 min 56 s of 1,800 s (26%).
> - Longest base probe wait: 1.26 s on message_deliveries. No probe failed.
> - Longest batch: comments 5.39 s (p50 664 ms, p90 2.09 s).
> - Other longest batches: refs_result_forms_owed 4.63 s, comment_deliveries 4.50 s, embeddings_park_and_twin 4.27 s at 1000, comment_mentions 2.74 s, comment_block_state 2.41 s, embedding_window_states_dropped 2.75 s.
> - comments_watermark: 172 ms per batch, 17% of the comments step.
>
> On this node, p50 batch times are 0.5 to 1.3 s, and the longest batch is 4 to 8 times its step's p50. The spikes are not only proportional to batch size.
>
> `cp-plan` (gs://<build-bucket>/out/legion/20261224T072946Z-73716c980e11-88a2, PASSED; slow node, seed 10m09s) ran EXPLAIN ANALYZE of one `embedding_window_states` batch of 2,500 rows, a third of the way in, at 100,000 messages:
> - Old join (`m.id::text = …`): 2.44 s, then 0.88 s after `analyze comments`. Each was a Hash Join over all 64,886 remaining rows before the limit.
> - Joined by uuid key with no limit-first CTE: 1.88 s, then 1.05 s. Also a Hash Join over the remaining rows.
> - Rows limited in their own CTE first, then joined: 28 ms, then 22 ms. A Nested Loop over 2,500 rows.
>
> CopyPassTests' keyed form limits first and joins by uuid, so it should cost no more than that last form. Its run on the whole copy is still item 1.

# CopyPassMeasure: the batched copy pass at 100,000 messages

Status: DONE_WITH_CONCERNS. The numbers, the constants, the docs and the fragment are in. Still to do (see "Where I stopped"): measure `embedding_window_states` again with CopyPassTests' keyset fix, and run once more with nogo validations on.

## Harness

- Scratch package `/legion/scratch/tmp/msscale.gb5C/copypass/migrationscale/`. It is the MigrationScale harness with two changes:
  - The sampler's locktype filter is fixed: only `locktype = 'relation'` names a table lock, so extension locks no longer show as `<table>:Exclusive`.
  - `copypass_test.go` replaces `scale_test.go`, and `plan_test.go` is new.
- `TestReleaseOneCopyPassAtScale`:
  - seeds 100,000 messages and 250,000 comments that never were messages, with a 100-deep chain;
  - applies all 64 migrations above the base, each with `MigrateThrough`, then `EnsureMovedCommentVectorPartitions`;
  - runs `store.CopyMovedPosts` one step at a time (`StopAt`), each step on a pool of its own;
  - runs `docs.DrainCopiedBlockTexts`, then `store.MarkMovedPostsCopyDone`.
- While it runs, a one-row base update (ROW EXCLUSIVE, then `FOR NO KEY UPDATE`) probes each of 24 tables every 250 ms. `pg_locks` is sampled every 50 ms.
- With `track_functions = 'all'`, it reads each step's change in `pg_stat_user_functions`.
- Batch time is the time between two `AfterBatch` calls: begin, record read, statement, cursor write and commit. It is an upper bound on how long the batch holds a base row.
- Patch: `copypass/mkpatch.sh` (the workspace's `packages/envoy` jj diff plus the harness), plus `novalidations.patch`, which appends `build --norun_validations` to `.bazelrc`.
  - The store package fails nogo at this head (indexwriters, threadwrites and itemwriters on `moved_posts_copy.go`). I told Main, and CopyPassTests owns the fix. Main agreed to measure this way.
  - `run-alone.sh`'s build step stops on a failed build, so a `BAZEL_ARGS` flag alone could not skip nogo.
- Seed: 100,000 messages (294,846 blocks, 26,885 attempts, 355,893 embeddings, 347,330 window states) and 250,000 comments, 2.0 GB after `vacuum (analyze)`. The deepest thread is 99. PostgreSQL 18.7 with fsync off and synchronous_commit off, so commit costs less than in production.

## Runs (ref 73716c98 unless noted; label `//packages/envoy/internal/dispatch/store/migrationscale:migrationscale_test`, all PASSED)

| name | run id | constants | mode | node |
|---|---|---|---|---|
| cp-ladder3 | gs://<build-bucket>/out/legion/20261224T064905Z-73716c980e11-9bfc | first guesses | ladder: 3 batches at each size, then the step's own | fast (seed 2m28s) |
| cp-base3 | gs://<build-bucket>/out/legion/20261224T064905Z-73716c980e11-f3de | first guesses | production (BatchRows 0) | slower (seed 3m16s; per-row times about 1.6x) |
| cp-tuned2 | gs://<build-bucket>/out/legion/20261224T070854Z-73716c980e11-8894 | tuned, except park-and-twin 2000 and window states 2500 | production | fast (seed 2m09s) |

Logs: `/legion/scratch/tmp/impl/merge2/jobs-alone/<name>.art/out/labels/bazel.log`. Tables: `bash /legion/scratch/tmp/msscale.gb5C/copypass/table.sh <bazel.log>`.
Runs I started and did not collect, because the budget ran out: `cp-tuned` (the same patch as cp-tuned2) and `cp-final` (the constants as set below, with `embedding_window_states` at 2500, before I set it back to 5000). Collect them with `collect-alone.sh cp-tuned cp-final`. Their runner files may be empty if my session ended first.

## Each step (cp-tuned2, the tuned run; batch time in ms)

| step | batch size | batches | step time | longest batch | p50 | longest probe wait |
|---|---|---|---|---|---|---|
| message_threads | one statement | 1 | 0.6 s (cp-ladder3 0.54 s) | | | 0 |
| comments | 500 | 201 | 47.9 s | 416 | 234 | 17 ms on messages |
| comments_without_root(+answers) | 1000 | 1 + 1 | 0.2 + 0.4 s | 392 | | 0 |
| embeddings_park_and_twin | 2000 in this run; set to 1000 | 4 | 1.4 s | 577 (947 on the slower node at 2000; 273-309 at 1000 in cp-ladder3) | 522 | 0 |
| comment_mentions | 5000 | 9 | 3.3 s | 484 | 409 | 0 |
| comment_deliveries | 2500 | 12 | 3.9 s | 431 | 373 | 142 ms on message_deliveries |
| comment_deliveries_dropped | 5000 | 7 | 0.4 s | 159 | 33 | 0 |
| comment_block_state | 5000 | 21 | 9.1 s | 530 | 444 | 439 ms on message_block_state |
| comment_blocks | 10000 | 31 | 11.8 s | 442 | 393 | 180 ms on message_blocks |
| comment_blocks_dropped | 5000 | 60 | 5.5 s | 147 | 89 | 0 |
| comment_block_refs (+dropped) | 5000 | 6 + 6 | 1.1 + 0.15 s | 267 | | 123 ms |
| embedding_window_states | 2500 in this run; set back to 5000 | 40 | 11.9 s | 725 (see finding) | 334 | 2 ms |
| embedding_window_states_dropped | 5000 | 21 | 4.5 s | 394 | 213 | 4 ms |
| refs (+dropped) | 5000 | 6 + 6 | 1.0 + 0.45 s | 305 | | 0 |
| the 3 large owed queues (+dropped) | 5000 | 16 + 16 each | 2.5-2.9 s each | 280 | | 2 ms |
| every other step | as before | 2-7 | under 0.4 s | under 200 | | under 141 ms |

- Copy total: **1 min 54.9 s**, 592 batches.
- Longest batch: 725 ms, in `embedding_window_states` at 2500. Its next tuned run should be at 5000 with the fix. Every other step stayed under 580 ms.
- Longest base probe wait during the copy: **439 ms** (message_block_state). No probe failed. The sampler saw no write-blocking relation lock in any step.
- Whole migrate run: migrations 1.2 s, partitions 10 ms, copy 1 min 55 s, drain 10.2 s, so **2 min 06 s of the Job's 1,800 s (7%)**.
  - On the slower node, with the first guesses (cp-base3): 3 min 09 s (copy 2 min 55 s, longest batch 1,250 ms in `embedding_window_states` at 5000).
  - Not counted: main's other release passes, because the seed holds no events or artifacts, and the search-index build after the passes.
- No copy statement ran past auto_explain's 3 s. The 15 slow statements in the server log are all the seed's.

## Ladder (cp-ladder3, mean batch ms by size; the slope of the curves set the sizes)

- comments: 100 → 81, 250 → 113, 500 → 217, 1000 → 458, 2000 → 885.
  - At 250 across the whole step, batches took 110-125 ms, with spikes to 258 ms among the deepest replies.
- comment_block_state: 1000 → 78, 2500 → 261, 5000 → 439, 10000 → 855, 20000 → 1340 (max 1795).
- comment_blocks: 5000 → 186, 10000 → 375, 20000 → 858.
- comment_mentions: 5000 → 455 (max 534).
- comment_deliveries: 2500 → 344, 5000 → 690.
- embeddings_park_and_twin: 1000 → 287, 2500 → 551.

## Constants set (packages/envoy/internal/dispatch/store/moved_posts_copy.go, `batch:` values and the comment above `movedPostsCopySteps`)

- comments 250 → **500**
- embeddings_park_and_twin 2000 → **1000** (it took 947 ms at 2000 on the slower node)
- comment_mentions 2000 → **5000**
- comment_deliveries 1000 → **2500**
- comment_block_state 2000 → **5000**
- comment_blocks 5000 → **10000**
- embedding_window_states: still **5000**. I tried 2500 and set it back: its batch cost does not depend on the batch size (see the finding).
- Every other step is unchanged.

## Watermark triggers (kept as they are; the architect accepted the numbers, envoy 3b2f09d6)

- comments step: `comments_watermark` 7.2 s of the step's 47.9 s (15%). That is 100,000 calls, about 0.07 ms each, and **36 ms per 500-row batch**. Nested `comment_list_mark` is 6.8 s of it.
- comment_mentions: `comment_side_table_watermark` 2.1 s of 3.3 s (63%), 235 ms per batch.
- comment_deliveries: `comment_side_table_watermark` 2.3 s of 3.9 s (57%), 188 ms per batch.
- On the slower node, its share of these steps was 68-71%.
- Across the whole copy, the triggers cost about 11.6 s of 115 s. They put no batch past the bound, so their firing once per comment stays.

## Finding: embedding_window_states (fixed in SQL by CopyPassTests, not measured yet)

- The step joined comments on `m.id::text = substring(owner_key …)`, which no index serves.
- In the pod's plan probe at 10,000 messages (`plan_test.go`, log `/legion/scratch/tmp/tmp.C1IawezZCF/plan1.log`), each batch is a Hash Join of every remaining window state with every moved comment, then a Sort, then LockRows and Limit. That held before and after `analyze comments`. The rows are locked only after the sort.
- On the Jobs, per-batch time followed the rows left, not the batch size:
  - fast node: 600-830 ms at any size from 2,500 to 20,000, falling to about 50 ms near the end of the step;
  - slower node, at 5000: from 1,250 ms down to 56 ms.
  - In cp-tuned2, the first 12 batches took about 50 ms, then a batch jumped to 725 ms. I infer that a plan change after autoanalyze of comments caused the jump, but I did not observe it.
- CopyPassTests put a keyed form in the working copy, in both the step and its `_dropped` step: a CTE limited to N rows by `owner_key`, then a join to `comments_pkey` by uuid.
- The Job `cp-plan` (`TestWindowStatesBatchPlan` at 100,000 messages) compares the old join with two other forms; it is running.

## Docs and changelog (all in the workspace)

- `packages/envoy/internal/dispatch/store/README.md`, "Rolling releases":
  - a new paragraph after the progress-deadline sentence: a copy of rows the build before still writes runs in committed batches, as a release pass, never in a migration;
  - in "Every stored message is a comment with the same id", the copy-migration sentence is replaced by a paragraph on the copy pass: its steps, batches, locks, record, retries, failure, the measured numbers, and the drain then mark-done order with readiness;
  - the arm sentences and the Go-code sentence say what the copy is now;
  - line 623 says "the copy", and line 625 names the park step.
- `packages/envoy/ARCHITECTURE.md` lines 81-83: the arm comes after every trigger; the copy is the first release pass, in committed batches, and the build serves after it; the message-table exception names the copy.
- `docs/site/src/content/docs/dispatch/server/processes.md`:
  - a new sentence: this build serves only once the copy is done, and readiness names `pass moved-posts-copy`;
  - a new cost bullet: a base write waits for a copy batch, about half a second;
  - the drain sentence: the pass drains, then marks the copy done.
- `docs/site/src/content/docs/dispatch/server/backfills.md` lines 169, 175 and 178: the copy is a release pass; its drain runs after every step ends and before it marks the copy done; on a failed drain the pass logs and still marks the copy done.
- `packages/envoy/.changes/unreleased/INFRA-9373-Added-20261224-080000.yaml` (Added).
- `bun scripts/semantic-line-breaks.ts`:
  - exit 0 on ARCHITECTURE.md, processes.md and backfills.md;
  - exit 1 on the store README, only on lines 385-396 and 708-713, which I did not write. My lines (251-254, 593-610, 623-625) are clean.
- The existing fragment `INFRA-9373-Added-20261224-041955.yaml` still says the drain runs "right after the migrations". It now runs as the copy pass's last step, before mark-done. It is outside my scope; someone should edit it.

## Where I stopped (what remains)

1. Measure `embedding_window_states` again with the keyed fix that is in the working copy now. A snapshot and compile check (`ws7.patch`, `cp7.patch`) was being built when the budget ran out.
   - Run: `FILTER='^TestReleaseOneCopyPassAtScale$' BAZEL_ARGS='--test_timeout=3600' bash /legion/scratch/tmp/impl/merge2/run-alone.sh 73716c980e11bc878f8bf6865997ecdc1e8b62c7 cp-wsfix /legion/scratch/tmp/msscale.gb5C/copypass/labels.txt /legion/scratch/tmp/msscale.gb5C/copypass/cp7.patch`.
   - Run it twice, for a chance of a slower node. Read the node's speed from the seed time (2m09s-2m28s fast, 3m16s slow) and from the comments step's ms per row.
2. Once CopyPassTests reports nogo green, make one whole run with validations: build the patch with `mkpatch.sh` alone, without `novalidations.patch`.
3. Update the README sentence at line 604 and the fragment's numbers to that final run. They now carry cp-tuned2's 0.58 s, 0.44 s and 1 min 55 s, and the fragment's "about half a second" and "about 2 minutes".
4. Collect `cp-tuned`, `cp-final` and `cp-plan` if they finished.

## Not sure of

- Node variance is about 1.6x per row between the Jobs I got. The constants aim at about 0.5 s on the fast node, which leaves room under 1 s on the slower one. Production disk and fsync are slower than this test server's.
- The batch time includes the commit, and this server runs with fsync off, so a production commit adds a WAL flush to each batch.
