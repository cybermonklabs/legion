# MigrationScale: release 1's migrations at production scale

Status: DONE_WITH_CONCERNS.
- The fix of `20261223091206` is in the workspace: at 34,551 posts it takes 2.07 s instead of 241.5 s and writes the same rows.
- All five Job runs finished.
- `20261223091200_comments_copy` takes 2m58.7s at 100,000 messages, and a base write to a message waits that long. It is for the architect.
- The copy equality tests did not run in the checks Jobs, because of sharding (see "Checks"). They still have to run with the fix.

## For the architect (before any design change)

- **`20261223091200_comments_copy` takes 2m58.7s at 100,000 messages on a 4-CPU Job** (run `…-4b23`). For that time a probe that updates a message waited 2m56.1s. At the census count of 34,551 messages it took 44.7 s with the deepest thread at depth 2, 46.3 s at depth 29 and 50.4 s at depth 99 (run `gs://<build-bucket>/out/legion/20261224T050129Z-cf33fc9a0aef-6b78`, log `jobs-alone/ms-depth.art/out/labels/bazel.log`). The 100,000-message time is 3.5 times the census time for 2.9 times the messages, so it grows slightly faster than the count. It is 1m01s under pgmigrate's 5-minute statement bound.
- For its whole run this migration holds a `for share` lock on every message row it copied. A base edit, delete or settle of any message waits until the migration commits. That is 45 to 50 s at the census count. The relation locks it holds (ROW EXCLUSIVE on comments, ROW SHARE on messages) block no base write.
- **Where the time goes.** The statement for depth 0 took 4.1 s and the one for depth 1 took 3.1 s. They are the only statements of the migration that ran over 3 s (auto_explain at 3 s, nested statements included). About 37 s remain after the last logged statement. I infer that this time goes to the deferred constraint trigger `comments_watermark` at commit: one call of `comment_list_mark` for each copied comment, about 1.1 ms each [INFERENCE: not measured directly on a Job yet]. In the pod, at 8,000 posts, the insert of the roots took 3.0 s and `set constraints all immediate` took 6.4 s for those same roots. The pod is gVisor, so its times are only a ratio.
- **Thread depth is not the cause.** The time hardly moves from depth 2 to depth 99. I wrote a version that finds each depth from the depth before it, with no walk of every thread at each depth (`/legion/scratch/tmp/msscale.gb5C/alt/20261223091200_comments_copy.up.sql`). In the pod it leaves the same rows: the same comments, user_threads, comment_list_marks, comment_watermarks and search queue, at 3,000 and at 20,000 posts with a 100-deep chain. At 20,000 posts it took the same time (1m46s against 1m46s). **I did not apply it**, because it does not remove the cost.
- **Not decided, and for the architect:** whether 45 to 130 s of row locks on every message, while the base serves, is acceptable, or whether the per-row watermark work of the copied comments should move out of this transaction (a design change). Both are the architect's call.

## Size assumed, and why

- The copy migrations read every message of every project, one statement each. So the count that bounds them is the whole database's count, which is at least the largest project's (INFRA).
- Production's counts written in the repository:
  - 26,921 messages on 2026-11-20, in the header of `20261120140004_events_message_state.up.sql`;
  - 29,642 messages on 2026-11-24, in the header of `20261124162631_messages_deleted.up.sql`;
  - 34,551 messages and 210,709 comments in the census behind `dispatch-seed --profile expert-press` (`cmd/dispatch-seed/sizes.go`, commit `0aee06c7ea` of 2026-12-08).
- From 2026-11-20 to 2026-12-08 the messages grew by about 424 a day. At that rate production holds about 41,300 messages on 2026-12-24. No tool here reads production's live counts: Dispatch's API has no count route, and this pod cannot read the masked dump of agent-infra #13773.
- The whole-sequence seed is 100,000 messages: 2.4 times the extrapolated count and 2.9 times the census. It adds 250,000 comments that were never messages. Its shape:
  - 75% issue posts: 85% in INFRA, 20% of all issue posts on 10 hub issues; 55% roots, 35% replies, 10% replies to replies; about 4.4 blocks each; about 1.5 windows each, 95% embedded; 30% cite an issue; 1% deleted and 5% edited, each with its history; 15% to a session and 3% to a role, each with its attempts.
  - 25% direct posts, plus broadcasts with 3 copies each.
  - One chain 100 replies deep.
  - Side tables: keys, request_keys, pins, word questions, kept expiries, going posts, ask rewrites, notes, and a few rows left owed in each queue.

## The fix of 20261223091206

The cause is in `packages/envoy/internal/dispatch/store/migrations/20261223091206_comment_block_state_copy.up.sql`. The final insert built each post's `blocks` with a scalar subquery over the materialized CTE `changed`, and `planned` had `exists (select from changed k where k.message_id = s.message_id)`. A CTE scan has no index, so each post read all of `changed`, which holds about 5 rows for each post on a first copy. The work grows with the square of the posts: about 6×10⁹ row reads at 34,551 posts.

The change keeps the design and the result:
- A new CTE `listed` aggregates `changed` once for each post (`jsonb_agg(... order by k.block_id)` with `group by k.message_id`).
- `planned` joins it with `left join listed l on l.message_id = s.message_id`, carries `l.blocks`, and tests `l.message_id is not null` where it used `exists`.
- The final insert writes `coalesce(p.blocks, '[]'::jsonb)`.

One join row matches each post, so neither the rows nor the values change. The file is not on main (`git cat-file -e origin/main:<path>` fails), so the pre-merge edit check, which compares against main, does not apply to it. A database that applied the old text of this file, such as a lane, would refuse the new checksum and need a reset. The release-1 migrations were renamed recently and carry no `replaces` lines, so I added none.

Evidence so far:
- Pod only (not a measure of time): the old and the new statement leave the same `comment_block_state` and `comment_block_texts_owed` digests at 300, 600 and 1,000 posts. At 1,000 posts the old one took 623 ms and the new one 251 ms.
- Job, run `gs://<build-bucket>/out/legion/20261224T050129Z-cf33fc9a0aef-f23e` (log `jobs-alone/ms-series.art/out/labels/bazel.log`; label PASSED). EXPLAIN (ANALYZE, BUFFERS) of each statement, after `20261223091205`, on posts of about 3.4 blocks each, in a transaction it rolls back:

  | posts | before the fix | after the fix | same rows |
  |---|---|---|---|
  | 2,000 | 0.856 s | 0.114 s | yes |
  | 4,000 | 6.93 s | 0.251 s | yes |
  | 8,000 | 25.8 s | 0.410 s | yes |
  | 16,000 | 60.3 s | 5.38 s | yes |
  | 34,551 | 241.5 s | 2.07 s | yes |

  "Same rows" means equal md5 digests of `comment_block_state` (34,551 rows at the largest size) and `comment_block_texts_owed` (34,380 rows). I have no explanation for the 16,000-post time after the fix (5.38 s against 2.07 s at 34,551) [not investigated].
- **Plan before, at 34,551 posts:** `Execution Time: 241541.858 ms`. The time is `SubPlan 11`, the `jsonb_agg` subquery: `CTE Scan on changed k_1 (actual time=3.308..6.591 rows=3.44 loops=34380)`, with `temp read=46721061`. `changed` (118,400 rows) spilled to a temporary file past `work_mem`, and each of the 34,380 posts read it again. The `exists` subplan (`SubPlan 6`) was `never executed`, because `comment_block_state` was empty and the first branch of the CASE answered. It costs the same way once comment rows stand.
- **Plan after, at 34,551 posts:** the whole EXPLAIN took 2.07 s, of which the outer `Insert on comment_block_texts_owed` took 1633.6 ms. `changed` is read once: a `Hash Join` of `message_blocks` with `source` (118,400 rows), sorted and grouped by `GroupAggregate` into 34,380 rows, then joined by `Hash Left Join` to the posts.

## Each migration's time and longest lock

Run `gs://<build-bucket>/out/legion/20261224T050129Z-cf33fc9a0aef-4b23`, label PASSED, log `jobs-alone/ms-whole.art/out/labels/bazel.log`, with the fixed 206. The seed took 9m04s and holds 2,016 MB after `vacuum (analyze)`:
- messages=100000, message_blocks=294846, message_block_state=100000, message_block_refs=22431, message_deliveries=26885, post_body_history=4494;
- embeddings=355893, embedding_window_states=347330, refs=97444;
- comments=250000, comment_blocks=750000, user_threads=216560;
- deepest thread 99.

All 89 migrations above the base took 4m41s together, each applied alone with `MigrateThrough`. Every migration not listed below took under 1 s.

"Longest base write wait" is the longest wait of a probe that ran during the migration. Every 250 ms, on each of 23 base tables, a probe takes the locks an UPDATE of one row takes: ROW EXCLUSIVE on the table and FOR NO KEY UPDATE on the row. No probe failed.

| migration | time | longest base write wait | why the write waits |
|---|---|---|---|
| 20261223091200_comments_copy | **2m58.7s** | **2m56.1s on messages** | `for share` on every message until commit |
| 20261223091201_embeddings_park_and_twin | 21.9 s | 0.76 s | `for update` only on the pending windows; the probed row was embedded |
| 20261223091207_comment_blocks_copy | 20.7 s | 17.3 s on message_blocks | `for share` on every block |
| 20261223091205_comment_deliveries_copy | 16.4 s | 16.1 s on message_deliveries | `for share` on every attempt |
| 20261223091204_comment_mentions_copy | 12.6 s | 1.1 s on comments | `for share` on messages with a target |
| 20261223091206_comment_block_state_copy | 9.95 s | 17.4 s on message_block_state* | `for share` on every state row |
| 20261223091209_embedding_window_states_copy | 6.9 s | 6.5 s on embedding_window_states | `for share` on every message window state |
| 20261223091227, 1208, 1222, 1226, 1218, 1213 | 1.2 to 2.3 s each | under 0.8 s | |

\* The 17.4 s includes the EXPLAIN ANALYZE of the fixed statement (16.8 s), which ran just before the migration and holds the same row locks. The migration alone took 9.95 s.

- **Over a minute: `20261223091200_comments_copy`, 2m58.7s.** For that whole time a base write to any message waits. That is close to pgmigrate's 5-minute statement bound (`MigrationStatementTimeout`) and to the 500 ms lock_timeout cycle the header expects. This is for the architect before any change of design (see the section at the top).
- No migration waited on a lock (`migration_lock_waits` was empty in every line). No lock was held past its lock_timeout by the migration itself.
- The most locks one migration held at once was 151, in the comments copy. It takes no lock for each row.
- The plan of the fixed 206 at 100,000 messages: the EXPLAIN (ANALYZE, BUFFERS) took 16.8 s. It left `comment_block_state=350000` and `comment_block_texts_owed=98891`.
- The fast DDL migrations finished between two 50 ms samples, so their table locks are missing from the lines. Each one's time (7 to 160 ms) bounds every lock it held.

Known defect in that run's lock lines: the sampler did not filter `pg_locks.locktype`. Relation extension locks (`extend`, mode ExclusiveLock) show up as `<table>:Exclusive`. They also appear in the depth series, on comments, user_threads, search_term_queue and comment_list_marks. Read those entries as extension locks, not as table locks that block writes. The `longest_probe_wait` numbers do not have this defect: they time a real `lock table ... in row exclusive mode` plus `select ... for no key update` of one row, every 250 ms, on 23 base tables.

## The migrate step's work after the migrations

Same run (`…-4b23`), at 100,000 messages, after all 89 migrations:
- `store.EnsureMovedCommentVectorPartitions`: 156 ms.
- `docs.DrainCopiedBlockTexts`, TextsDrain's working-copy code (in my scratch patch only): drained 98,891 posts in 30.8 s, with no error. The longest probe wait meanwhile was 690 ms, on user_issue_state. Afterwards `comment_block_texts_owed=0` and `comment_block_texts=292293`. That is well inside the drain's 5-minute budget (`copiedBlockTextsBudget`).

## Checks

Both runs were still running when I stopped:
- `ms-checks`: the fix of 206 only, guard pin. Output: `/legion/scratch/tmp/msscale.gb5C/ms-checks.out`.
- `ms-checks-base`: no patch, guard pin. Output: `ms-checks-base.out`.

Labels: `//packages/envoy/internal/dispatch/store/cmd/coldmigration:coldmigration_test`, `store:store_test`, `refs:refs_test`, `docs:docs_test` and `//packages/envoy/cmd/dispatch:dispatch_test`.

Test filter: TestAColdMigrationOfTheWholeSetStaysUnderTheBound, the five tests of `moved_posts_copy_test.go`, TestEachMessageShapeIsCarriedIntoItsComment, the two of `moved_posts_mirror_blocks_test.go`, the three of `moved_posts_mirror_test.go`, TestEachReaderJudgesEachBlockOfAMovedPostByItsOwnRevision, the two texts-arm tests, and TestBaseWritesBetweenTheTriggersAndTheCopyAreEqualAfterIt.

**The copy equality tests did not run in either Job.** Both runs passed all five labels and printed `Executed 5 out of 5 tests: 5 tests pass`:
- with the fix (`ms-checks`): `gs://<build-bucket>/out/legion/20261224T050153Z-cf33fc9a0aef-b472`;
- without it (`ms-checks-base`): `gs://<build-bucket>/out/legion/20261224T050129Z-cf33fc9a0aef-255e`.

The labels `store_test`, `docs_test` and `dispatch_test` are sharded by the repository's own wrapper. Run by their base label, each ran only shard 0. For store_test the log line reads `wrapper.sh: shard 0 of 30: 21 of the 603 tests ... declares`, followed by `testing: warning: no tests to run` (`jobs-alone/ms-checks.art/out/labels/bazel.log:150-154`). None of the filtered tests was in shard 0.

What did run, with the fix:
- `coldmigration_test`: `cold migration: 382 migrations of Dispatch's set hit or read 535154 blocks on an empty database; the bound is 900000`, then `cold migration: ok`. That is the bound in blocks, not the 20 s time.
- `TestEachReaderJudgesEachBlockOfAMovedPostByItsOwnRevision` (refs_test): PASS. The same test also passed without the fix.

**Still to run with the fix:** the five tests of `moved_posts_copy_test.go`, TestEachMessageShapeIsCarriedIntoItsComment, the two of `moved_posts_mirror_blocks_test.go`, the three of `moved_posts_mirror_test.go`, the two texts-arm tests of docs, and TestBaseWritesBetweenTheTriggersAndTheCopyAreEqualAfterIt. Each needs the label of the shard that holds it (the `<label>_shard_<n>` form the api runs used), or a filter that the wrapper's shard choice honours.

Until those run, the evidence that the fixed 206 writes what the old one wrote is the series in "The fix of 20261223091206": equal digests of both tables at five sizes, on posts that the base indexed and that hold no comment-side rows. That series does not cover posts where a trigger already carried comment rows, which TestTheCopyMakesARowAnEarlierTriggerCarriedEqual covers.

## How it was measured

- The scratch test lives only in the patch `/legion/scratch/tmp/msscale.gb5C/measure.patch`. Its tree is `/legion/scratch/tmp/msscale.gb5C/tree`, its pristine copy of cf33fc9a is `base`, and `mkpatch.sh` rebuilds the patch from the two.
  - It adds the package `internal/dispatch/store/migrationscale` and its target `migrationscale_test`: services postgres, deadline 3500.
  - It holds the fixed 206, a copy of the old 206 under testdata, and TextsDrain's `docs/moved_block_texts.go`.
- It makes its own database, migrates through `20261222210717`, seeds by SQL with block hashes and windows from `itemblocks`, and runs `vacuum (analyze)`. It then applies each migration with `MigrateThrough(version)` and times each one.
  - It samples `pg_locks` every 50 ms.
  - The server has auto_explain at 3 s with nested statements, and `log_lock_waits`.
  - A migration that the runner's 5-minute statement timeout ends is applied again with no bound and recorded, so the migrations after it are measured too.
- Job command: `FILTER=... BAZEL_ARGS='--test_timeout=3600 ...' bash /legion/scratch/tmp/impl/merge2/run-alone.sh cf33fc9a0aefc7d1a9089b41381d9a4f672174e6 <name> labels-measure.txt measure.patch`.
- The checks used `labels-checks.txt` with `fix-206.patch` (or `-`) and the guard pin.
- Two of the Jobs ran on the same node (`hb8k`): ms-series and ms-whole.

## What remains

1. Run the copy equality tests with the fix on the labels of the shards that hold them (see "Checks").
2. The architect decides on `20261223091200_comments_copy`: 2m58.7s at 100,000 messages, with every message row locked against base writes for that time. My guess of where the time goes, the `comments_watermark` trigger at commit, is still to measure on a Job (`track_functions = 'all'`, or `TestCommentsCopyProfile`).
3. Optional: fix the sampler's `locktype` filter, so extension locks stop showing as `<table>:Exclusive`.
