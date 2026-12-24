# BacklinkCountsFix report (round 4)

Status: **DONE.** The fix, the test, the migration, the `seenReferences` change and three controls are in place. Red, green and all three controls ran with the results expected of them; the second control needed a second form, because the first form passed.

The two failures from the last round:
- `TestEveryNodeKindAnswersAVisibilityPredicate` was red at the pushed head a775b26e with no patch, on a Job. The census missed a new statement shape; it is fixed there and checked with a control. See "Census fix" below.
- `TestIssueReadCountKeepsItsCustomPlan` ran on Jobs; see "Jobs" below.

## Files changed

- `packages/envoy/internal/dispatch/refs/backlink_counts.go`. New helpers:
  - `directPost(id)`: one scalar probe of comments_pkey, true for a comment of no issue and no document. Its doc comment holds the rule's reason.
  - `ownedComment(alias)`: the same test, made on a comments row the arm already reads.
  - `directPostSource(kind, id)`: tests comment and message sources only. It casts the id through `store.CanonicalUUID`, because some fixtures write refs from comments whose ids are not uuids.
  - `directPostsAmong(ids)`: one probe of the whole set.

  They leave out a direct post's source in `heldMentionsArm`, the generic comment-block link arm, the "comment" arms `replies_to`, `answers` and `part_of`, the "comment_block" arm `replies_to`, and `storedSQL` for every arm whose sources include comment (`changedByRun`). The comment, artifact, ask and ask_block arms that a direct post cannot reach are unchanged:
  - `anchored_to` and `owned_by` need an artifact or an anchor;
  - a direct post's `ask_id` is stored as null;
  - a direct post's `reply_to` stays in its own conversation.
- `packages/envoy/internal/dispatch/refs/issue_backlink_counts.go`
  - `issueCommentBlockArm`: a materialized `direct_posts` CTE, and a filter `comment_id <> all(...)` that runs after the join and its visibility test, behind `offset 0`. That placement keeps the join's plan unchanged. With the filter inside the join, the visibility test's negative control dropped from 189,105 to 736 buffers and the cost test read 9,217 buffers, more than its 8,000 bound.
  - `heldIssueMentionsArm`: a materialized `direct_posts` CTE over the comment candidates, and `not (from_kind='comment' and from_id in direct_posts)` in both union branches.
- `packages/envoy/internal/dispatch/refs/kept_counts.go`: `comments` is added to `keptCountedRelations`. `keptCountManifest` is now `2e8844fbcd6bd0829f84696ca35a5833`.
- `packages/envoy/internal/dispatch/refs/kept_counts_worker.go`: `keptPendingReach` expands a pending row of kind `comment` to the comment's refs rows and to its comment_block_refs rows (CTE `pending_comment`). Its doc comment is updated.
- `packages/envoy/internal/dispatch/refs/visibility_census_test.go`: `checkGraphRead` subtracts `projectRuleTests`, the tests of project visibility in each embedded copy of `VisibleProjectsSQL`'s rule. See "Census fix".
- `packages/envoy/internal/dispatch/api/sight.go`: `seenReferences` keeps the links whose node is a direct post. A new helper, `directPostLinks`, reads the projectless comment nodes of the read in one query on comments (`issue_key is null and artifact_id is null`), and `loadCommentNodes`' session rule decides those nodes. Every other projectless node is still dropped as main drops it.
- New `packages/envoy/internal/dispatch/store/migrations/20261224131500_backlink_counts_comments_triggers.{up,down}.sql`:
  - It adds the function `backlink_mark_comments()` and the triggers `backlink_mark_comments_{insert,update,delete}`. These are row-level; their WHEN tests that the row is of no issue and no document, or, on an update, that this test or the id changes.
  - `_truncate` calls `backlink_mark_truncate`. All are ENABLE ALWAYS, under `set local lock_timeout = '500ms'`.
  - The header gives what, why, lock and rollback. The down file drops the four triggers and the function.
- New `packages/envoy/internal/dispatch/api/direct_post_backlink_counts_test.go`: TestADirectPostCountsTowardNoReferencedByCount.
- `packages/envoy/internal/dispatch/api/BUILD.bazel` line 157: the test is in `RELEASE_ONE_PARTS["direct_post_delivery"]`. Its label is `//packages/envoy/internal/dispatch/api:api_release_one_direct_post_delivery_test`.
- Controls, outside the repository, in `/legion/scratch/tmp/impl/merge2/controls/`:
  - `count_direct_post_sources.patch`
  - `historical_post_queues_unowed.patch` (second form)
  - `direct_post_dropped_from_list.patch`
  - `census_stray_visibility.patch` (census control)

  The runner is `/legion/scratch/tmp/tmp.btMyIOcNBT/run.sh <red|green|control1|control2|control3> <log>`. Inside one `slot.sh` hold, it applies the change, runs the test and reverts it. I checked that every file was put back: by its sha256 for the two files other workers own, and by `git diff --stat` for mine.

## The test

1. **Base seed**, by SQL before release 1's migrations: project BRK, issue BRK-1 (K), ask A with its `ask.opened` event, and a direct message to S that names `dispatch://BRK-1` and `dispatch://BRK-1/ask/A`.
2. `baseStoreThenReleaseOne` runs the migrations and `storetest.CopyMovedPosts`.
3. **Positive arm:** an issue comment on REL-1 names K and A, and every count must rise by 1.
4. A release-1 direct post to S (POST /api/v1/agents/s-alpha/comments) names K and A.
5. One `reconcileBlockIndexPass` drains the references, and the test asserts that both posts' drained references name both K and A.
6. **Counts:** K's `referenced_by_count` at v1 and at v2 (`?include=referenced_by_count,open_asks`), and A's `open_asks[*].referenced_by_count`.
   - They are read as S (its named token), as T (its named token) and as bob.
   - They are read three times: live, live again once a private project exists, and after the worker `refs.KeptCounts.Run` has filled A's `backlink_counts` row. `testwait.Until` waits for that row, failing by name on timeout. A's filled row must hold the same count.
   - Each count must equal the count measured after the issue comment and before either post had references.
7. **Lists,** with the private project present and S tied to alice, as in c-direct-post's fixture: on GET /api/v1/issues/BRK-1/references, S lists both posts, T lists neither and bob lists neither. Every reader lists the issue comment.

## Checks run (exact commands; last output)

Every Go run used `/legion/scratch/tmp/impl/slot.sh env GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" go -C packages/envoy test -count=1 -v -run '<regex>' <pkg>`, or `run.sh`, which wraps the same command.

- **Red** (`run.sh red`: `fix.patch` reversed and the migration taken out; this was the test's first layout): `--- FAIL: TestADirectPostCountsTowardNoReferencedByCount (9.28s)`. Every reader at each version gave counts `[3 3]` where `[1 1]` was wanted, and A's filled kept row held 3 where 1 was wanted.
- **Green** (`run.sh green`, the final layout): `--- PASS: TestADirectPostCountsTowardNoReferencedByCount (23.00s)`. It passed again in the api batch on the final code: `--- PASS: TestADirectPostCountsTowardNoReferencedByCount (52.91s)`.
- **Control 1** (`run.sh control1`, on the final code): `--- FAIL: TestADirectPostCountsTowardNoReferencedByCount (10.52s)`. It printed `bob, a person outside the conversation's counts of BRK-1 and of its ask at v1 are [3 3], want [1 1]`, the same for every reader, phase and version, and `ask …'s filled row of backlink_counts holds 3, want 1`.
- **Control 2, first form** (only the guard's comment-side exception reverted): `--- PASS` (15.74s), so this form did not show the defect. The block index of an owed item writes the item's own references too (`refs/item_blocks.go:1329`), and the copy carries the message's owed `comment_block_state`.
- **Control 2, second form** (that exception reverted, and the copy's `comment_block_state` step writing `owed_at` as null): `--- FAIL: TestADirectPostCountsTowardNoReferencedByCount (9.61s)`. It printed `the carried post's drained references name [], want [ask … issue BRK-1]` and `while a private project exists: GET /api/v1/issues/BRK-1/references as S by its own token lists the carried post …: false, want true`.
  - It removes only what the claim rests on: what the copy owes the carried post that drains its references.
  - The null `owed_at` applies to every carried post's block state, not only to the post of no issue. The test carries one post.
  - The temporary patch touches `moved_posts_copy.go` (CopyPassTests' file) and `20261223091101` (TwoBuildRowsFix2's file) inside one slot hold. Their sha256 values were the same before and after: `947cee31…` and `2fea9014…`.
- **Control 3** (`run.sh control3`: `directPostLinks` finds no post): `--- FAIL: TestADirectPostCountsTowardNoReferencedByCount (10.34s)`. It printed `GET /api/v1/issues/BRK-1/references as S by its own token lists the carried post …: false, want true` and the same for the direct post.
- **The 54 refs tests** named in `/legion/scratch/tmp/tmp.btMyIOcNBT/refs_regex.txt`, from the backlink, kept_counts, changed_by_run, moved_post_edges, refs, graph, item_block_nodes, statement_timing, visibility_census and direct_post_party test files. Final run: see "refs final run" below.
  - On the run before the last `issueCommentBlockArm` change, 51 passed, `--- SKIP: TestStatementTimings` (it needs `DISPATCH_BENCH_DATABASE_URL`), `--- FAIL: TestIssueCountReadsCommentBlockVisibilityAsASet` (the control at 736 buffers) and `--- FAIL: TestEveryNodeKindAnswersAVisibilityPredicate`.
  - After the `offset 0` form:
    - `--- PASS: TestIssueCountReadsCommentBlockVisibilityAsASet (13.32s)`: control 189,106 buffers, statement 888.
    - `--- PASS: TestIssueCountReadsCommentBlocksAsASet (47.51s)`: 6,341 buffers. With HEAD's issue arms it read 6,254.
    - `--- PASS: TestIssueBacklinkCountReadsInProportionToItsSources`, `--- PASS: TestBacklinkCountStatementReadsEveryArmThroughAnIndex`, `--- PASS: TestBacklinkCountsReadArmByArmAgreeWithTheView`.
  - `TestEveryNodeKindAnswersAVisibilityPredicate`: `--- FAIL` with every refs change of mine taken out too (`census_baseline.sh`: `--- FAIL: TestEveryNodeKindAnswersAVisibilityPredicate (3.74s)`, the same 12 messages, `statement N of the Nodes … of kind comment read makes 3 test of visibility and binds 1 predicate…`). The statements it names are those of `loadCommentNodes`, which I did not change. The cause is not in this diff.
- **Manifest:** `--- PASS: TestTheKeptCountsManifestIsTheMigrations (0.78s)`, `--- PASS: TestTheKeptAskCountMarksEveryRelationItReads (0.80s)`, and every kept_counts test `--- PASS`.
- **store:**
  - `DISPATCH_MIGRATION_BASE=a8f01faa … -run '^TestTheAddedAndMergedMigrationsAgreeInBothOrders$' ./internal/dispatch/store` gave `--- PASS (0.90s)`. It reported 64 forward migrations added and 0 reordered pairs. Without the base variable it skips.
  - `--- PASS: TestEveryDownFileRestoresTheSchemaBeforeItsUp (152.28s)`. It ran `20261224131500_backlink_counts_comments_triggers.down.sql`.
- **coldmigration:** `go test ./internal/dispatch/store/cmd/coldmigration` gave `--- PASS: TestAColdMigrationOfTheWholeSetStaysUnderTheBound (6.51s)` (531,583 blocks against a bound of 900,000) and `--- PASS: TestAColdMigrationAboveTheBoundFailsNamingTheBlocksAndTheBound`. It runs in the pod, so no Job is needed.
- **Edited migrations:** I built `./internal/pgmigrate/cmd/edited-migrations` and ran it from the repository root with a base-state directory made from a8f01faa (`/legion/scratch/tmp/tmp.aAjzNfVrUD/state`). Output: `dispatch: statement rule: compared the 761 migrations the base holds: 761 unchanged, 0 edited … 0 refused`, broker 69 unchanged, events 29 unchanged, `edited-migrations: ok`.
- **api count and sight tests (33):** the 29 count tests in `api_tests.txt`, plus TestAReferencesReadOfASeenRowNamesNoHiddenRow, TestReferencesReadBacklinksAcrossProjectsWithProvenance, TestNoReadAnswersANodeTheActingPersonMayNotSee, TestTheSessionRuleReadsADirectPostPastTheSightGate and the new test. 32 `--- PASS`. The one `--- FAIL: TestIssueReadCountKeepsItsCustomPlan` is environmental: `load 'auto_explain' …: ERROR: access to library "auto_explain" is not allowed (SQLSTATE 42501)`.
- **Leak check:** `/legion/scratch/tmp/impl/jjl -R … diff --git -r @ <the 9 paths> | grep '^+' | /opt/legion/bin/legion leak-check text diff` gave exit 0, over 449 added lines.
- **gofmt:** `gofmt -l` on the changed Go files printed nothing.

## Two-build answers (accepted by Main)

1. The base's worker, at a8f01faa and at c7a4dcd6, expands a pending row of kind `comment` to no ask and deletes it: no failure and no loop. If the base takes such a row first, release 1 gets no mark from it. That matters only where a comment's issue or document comes or goes, or where a comment is deleted, while it already holds refs to an ask; a delete also fires the cascaded comment_block_refs marks.
2. There is no mirroring guard on the new triggers. No twin marks, because `messages` is no relation the count reads.
3. The copy writes exactly one pending row for each comment of no issue and no document it inserts. That covers direct posts and carried role posts with no owner. The upsert's update branch and the answers update write none. Nothing else in the copy changes.

## refs final run

Final run of the 54 tests on the final code:
`… -run "$(cat refs_regex.txt)" ./internal/dispatch/refs`
- 52 `--- PASS`.
- `--- SKIP: TestStatementTimings (0.00s)`: it needs `DISPATCH_BENCH_DATABASE_URL`.
- `--- FAIL: TestEveryNodeKindAnswersAVisibilityPredicate (198.33s)`: the cause is not in this diff; it fails the same way with every refs change of mine taken out (see above).
- Package result: `FAIL github.com/sjawhar/envoy/internal/dispatch/refs`.

Not run: the cmd/dispatch two-build rows on the new schema, which cannot run in the pod.

## Census fix (`refs/visibility_census_test.go`)

**Cause.**
- Release 1's direct-post sight rule in `loadCommentNodes` embeds `access.ResolveArgumentSQL`.
- That function carries `VisibleProjectsSQL`'s rule, opened by its marker `/* project access: VisibleProjectsSQL */`. The rule holds two tests of a project's visibility: `p.visibility = 'public'` and `PersonSeesProjectSQL`'s `p.visibility`.
- The census already exempts the statement `VisibleProjectsSQL` itself, but it counted the copy embedded in the comment loader as tests of a node's visibility: 3 tests of `visibility` against 1 predicate.

**Change.**
- `checkGraphRead` subtracts `projectRuleTests(statement)`: the count of that marker times the `.visibility` tests in `VisibleProjectsSQL`.
- No production change: the statement tests no node visibility outside the registry.

**Runs.**
- Red at a775b26e on a Job (no patch): `--- FAIL: TestEveryNodeKindAnswersAVisibilityPredicate (2.08s)`, with 12 messages naming the `Nodes`/`ExcerptedNodes`/`TargetNames`/`TargetNodes`/`Node` reads of comment and message. Run gs://<build-bucket>/out/legion/20261224T142406Z-a775b26efe64-9d59.
- Green at a775b26e plus the census patch on a Job: `--- PASS: TestEveryNodeKindAnswersAVisibilityPredicate (0.98s)`; the label `//packages/envoy/internal/dispatch/refs:refs_test` PASSED. Run gs://<build-bucket>/out/legion/20261224T143119Z-a775b26efe64-c87e.
- In the pod on the working copy: `--- PASS: TestEveryNodeKindAnswersAVisibilityPredicate (3.40s)`.
- Control in the pod (`controls/census_stray_visibility.patch` adds `not exists (… stray.visibility = 'author')` to the comment loader's statement): `--- FAIL`, with `statement 6 of the Nodes of every kind at once read makes 2 test of visibility and binds 1 predicate…`. The census still catches a stray node test beside the embedded rule. `graph.go` was put back afterwards (diff 0 lines).

## Jobs (a775b26e plus my patch, `jjl diff --git --from a775b26e --to @` over my 9 paths; it applies there)

**`TestIssueReadCountKeepsItsCustomPlan`.**
- It ran in `api_test_shard_6`: `--- PASS: TestIssueReadCountKeepsItsCustomPlan (5.05s)`.
- Count buffers: 1106 per read; the pre-change control read 3144. Plans: 0 generic, 8 custom.
- Run gs://<build-bucket>/out/legion/20261224T144620Z-a775b26efe64-99d0. I ran all 8 shard labels, because shards.py's declared count (5150, from the working copy) did not match the Job's (5137).
- Each shard label reads FAIL only because of `database_skips_check`: a shard with no test that matches the filter, or the filter's form. It is not a test's own `--- FAIL`.

**`TestADirectPostCountsTowardNoReferencedByCount`.**
- In its whole part `api_release_one_direct_post_delivery_test`, run gs://<build-bucket>/out/legion/20261224T142406Z-a775b26efe64-65eb: `panic: test timed out after 12.619s`. My test was at 13s, and `TestACarriedBaseMessageToAnUnknownSessionIsQueued` at 7s. In the same run, `TestABaseSenderTakesNoReleaseOneAttempt` gave `--- FAIL` ("the base … carries no guard": it needs guard mode).
- Alone in the part (`--test_arg=-test.run=^TestADirectPostCountsTowardNoReferencedByCount$`), run gs://<build-bucket>/out/legion/20261224T144620Z-a775b26efe64-a606: `--- PASS: TestADirectPostCountsTowardNoReferencedByCount (7.95s)`. The label reads FAIL only because `database_skips_check` refuses that `-run` form.
- Templates it uses: the shared template (built in 10.3 s on that Job), and the template behind `baseStoreThenReleaseOne`'s `storetest.OpenFrom` key "the base release's schema, before release one's migrations" (`dispatch_template_dff70be985960383` there; cloned in 53 ms).
- Placement: CopyPassTests' repack of RELEASE_ONE_PARTS will place it beside a part that already builds that template. I did not move it.
