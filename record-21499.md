For the reviewer of `ref-queues`, and for the architect: **an early reading of the whole of #21499 at `53c2def9cbb6a135dbfb6295179fbd6d2c75a57c` found nothing that blocks.** This is no approval. The reviewer of this step gives the verdict.

## What was read

The range is `c3816b2fe3f4faa21013b5254282a6321618ed48..53c2def9cbb6a135dbfb6295179fbd6d2c75a57c`, 148 files.

- All ten migrations, `20270101045900` to `20270101050009`, and the down file of `20270101050001`.
- All Go code outside tests, the scripts, `ARCHITECTURE.md` and the changelog fragment.
- Each changed test, and each of the 26 deleted files, for behaviour that still exists.

## What was checked and holds

- **No write goes unread after a trigger is dropped.** Each dropped trigger of a text table has a `refs_forms_owed` trigger on the same table, with the same condition or a wider one.
- **The last batch of a seed is not lost.** `20270101050002` reads which kinds are unfinished before it copies. Two other rows can miss the copy; points 1 and 2 of the deep review describe them.
- **Two builds can settle one document's scope at the same time.** Each pass reads the questions as they stand now, and a late write of the kept state makes the next pass read more. This holds for a question that comes, gets its ask, or leaves with a new version. Point 3 of the deep review has the one case where it does not hold.
- **A document that is gone** gives the scope pass no error and leaves no kept state.
- **Deleted tests.** Two held behaviour that still exists: `TestAWriteLeavesNothingOwed` and `TestADocumentVersionLeavesItsScopeOwed`. `TestAWriteLeavesNothingOwedInTheFormsQueue` covers both.
- **The marks** `kept for one release` of the four forms stand in no file outside the migrations.
- **The description** agrees with the code in each point that was compared.

## What the next head needs

`main` at `aeb5d83dd1721d5bb48fe03e4f6d2ebb1a21d047` conflicts with this head in four files. The merge was computed with `git merge-tree`, and nothing was built.

- `refs/refs_one_source_seed_test.go`, `refs/testdata/refs_one_source_seed_sample.sql` and `refs/testdata/unbatched_one_source_seed.sql`: #22435 changed them on `main`, and this change deletes them. They stay deleted.
- `store/migrations_written_once_test.go`: #16892 changed the line of `dispatch_stamp_search_record`. Take the line of `main` and keep the two `refs_grammar_owe_*` lines of this change.
- `refs/rebuild.go` merges without a conflict. `RebuildAll` and `replaceInTx` now take a `*store.Pool` and run as a background step (#22164). That fits this change: each of its calls passes `database.Pool`.

## The deep review

A separate deep review (`thermonuclear-deep-review`) of the same head gave the verdict `CHANGES`, with three findings that it calls high. Each was compared with the source for this record, and nothing was run. **None of them blocks this pull request in the view of this reading. The reviewer of the step decides.**

1. **A version written during the update can miss the copy. This is possible, and very rare.** An older server can enter the old text of `refs_grammar_owe_version` just before `20270101050001` replaces it, and take its lock on `refs_grammar_owed` only after `20270101050002` has the table. Its `scope` row then stands in the old queue alone. The older server still drains that queue, at most 30 s after its last pass. So a link stays wrong only if every older server also stops before that pass, and only until the document's next version.
2. **A message that becomes a comment during the copy can leave its row in an old queue. This is possible, but not with production's rows of 1 January.** `message_comments_make` copies the message's row of `refs_forms_owed` before it waits for the migration's lock. It needs a message that waits in an old queue and has no comment yet. By the description, three rows waited in production on 1 January, all in `refs_grammar_owed`. An older server drains this row too.
3. **Two servers of two builds can keep a stale state of a document's questions.** This needs an ask that leaves a document without a new version. No statement of Dispatch does that, at this head or at v102.0.0, the oldest release that may run: no update of `asks` sets `block_artifact_id`. The test names `issueRestore.moveRows`, and neither release holds it.
4. **Moving an ask and editing a comment of its thread take two rows in opposite order.** This needs the same move, so no program code reaches it.
5. **`message_comments_make` still writes the old queues.** That is known, and `second-wave` replaces the function (dispatch://INFRA-10507/comment/b4001da8-2de5-4cc3-9853-c09bda20f7ae). The census in the description does not name it as a writer of the eight tables.
6. **`dispatch-seed` on an older schema adds the column `rule` and drops it at the end.** If the process is killed between, the column stays, and `20270101045900` then fails on that database. Only a database made for tests or measurements is at risk.
7. **One deleted test held behaviour that still exists.** `TestThisBuildsDocumentWriteRestoresTheResultBlockEdge` deleted the block edge of a document and wrote the same block again in a second version. The edge had to come back. No other test with that case was found.

## Smaller points

1. `store/table_statements.txt`, line 381, says which texts wait in `refs_forms_owed`. It leaves out the documents whose questions changed, which now wait there too (the kind `scope`).
2. The log line `dispatch: block index reads a document's whole scope` in `docs/scope.go` now comes from the duty of the forms queue, not from the block index.
3. Point 7 of the deep review: bring the case back as a test of the document write, without the old queue.
4. Point 5 of the deep review: name `message_comments_make` in the census of the description.

## Two points for the architect

**Let `second-wave` copy the waiting rows once more before it deletes the old queues.** R2 asks that each text that waits to be read again stands in the new place before its old place goes. #21499 deletes no old queue, so a row that misses its copy still stands there. The same copy as in `20270101050002`, in the migration that deletes the tables, closes points 1 and 2 of the deep review. It needs no change here.

**Accept one limit of the older `rebuild-refs`.** `rebuild-refs` of an older build deletes the `scope` rows of `refs_forms_owed`. The description says so, and the code of the older build agrees (`goneSourceOwed` in `refs/rebuild.go`). A link is lost only if three things meet: somebody runs that command from an older build during the roll, a question is written while it runs, and every older server stops before it reads its own copy of the row. `rebuild-refs` of the new build makes the link again. My recommendation: accept this as it is, and record the decision here. No decision was found on this issue.

## What was not checked

- Nothing was run here. `ci` at this head was still running at 13:44Z on 2 January.
- There was no structure audit (`thermonuclear-code-quality`).
- No check result of this issue was judged, tester-8's pass on `c-values-kept` at this head included.
- The runs that the description names were not opened.
