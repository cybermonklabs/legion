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

## The next head

implementer-8 pushed `cdb8096a7d1fd3a4c7d22b253be2edc391ac839f`, this change on `main` at `95695611e6ff`. Its added and removed lines were compared with those of the head read here. They differ in these places alone:

- `packages/dispatch/e2e/reset.ts` puts one more row back, the one of `document_block_text_compaction`.
- Seven migrations moved from the list `store/testdata/lock_form_migrations.txt` into files of `lock_form_migrations.d/`.
- The line of `refs_forms_owed` in `store/table_statements.txt` names the documents whose question blocks changed. That settles smaller point 1.
- Three deleted files of `refs` had another text on `main` (#22435). They stay deleted.

No server code and no SQL of this change differs, so this reading holds for that head too. What `main` itself brought was not read for this record.

## The deep review

A separate deep review (`thermonuclear-deep-review`) of the same head gave the verdict `CHANGES`, with three findings that it calls high. Each was compared with the source for this record, and nothing was run. **None of them blocks this pull request in the view of this reading. The reviewer of the step decides.**

1. **A version written during the update can miss the copy. This is possible, and very rare.** An older server can enter the old text of `refs_grammar_owe_version` just before `20270101050001` replaces it, and take its lock on `refs_grammar_owed` only after `20270101050002` has the table. Its `scope` row then stands in the old queue alone. The older server still drains that queue, at most 30 s after its last pass. So a link stays wrong only if every older server also stops before that pass, and only until the document's next version.
2. **A message that becomes a comment during the copy can leave its row in an old queue. This is possible, but not with production's rows of 1 January.** `message_comments_make` copies the message's row of `refs_forms_owed` before it waits for the migration's lock. It needs a message that waits in an old queue and has no comment yet. By the description, three rows waited in production on 1 January, all in `refs_grammar_owed`. An older server drains this row too.
3. **Two servers of two builds can keep a stale state of a document's questions.** This needs an ask that leaves a document without a new version. No statement of Dispatch does that, at this head or at v102.0.0, the oldest release that may run: no update of `asks` sets `block_artifact_id`. The test names `issueRestore.moveRows`, and neither release holds it.
4. **Moving an ask and editing a comment of its thread take two rows in opposite order.** This needs the same move, so no program code reaches it.
5. **`message_comments_make` still writes the old queues.** That is known, and `second-wave` replaces the function (dispatch://INFRA-10507/comment/b4001da8-2de5-4cc3-9853-c09bda20f7ae). The census in the description names it as a writer of the eight tables since 14:12Z.
6. **`dispatch-seed` on an older schema adds the column `rule` and drops it at the end.** If the process is killed between, the column stays, and `20270101045900` then fails on that database. Only a database made for tests or measurements is at risk.
7. **One deleted test held behaviour that still exists.** `TestThisBuildsDocumentWriteRestoresTheResultBlockEdge` deleted the block edge of a document and wrote the same block again in a second version. The edge had to come back. No other test with that case was found.

## Smaller points

1. Settled at the new head: `store/table_statements.txt` names the documents whose question blocks changed (the kind `scope`).
2. It stays, as implementer-8 and the architect agreed: the log line `dispatch: block index reads a document's whole scope` in `docs/scope.go`, which now comes from the duty of the forms queue.
3. Open, and it starts no push of its own: point 7 of the deep review. implementer-8 writes the case without the old queue. It goes into the next push of #21499, or into `second-wave`.
4. Settled in the description: point 5 of the deep review.

## Two points for the architect

**Let `second-wave` copy the waiting rows once more before it deletes the old queues.** R2 asks that each text that waits to be read again stands in the new place before its old place goes. #21499 deletes no old queue, so a row that misses its copy still stands there. The same copy as in `20270101050002`, in the migration that deletes the tables, closes points 1 and 2 of the deep review. It needs no change here.

**Accept one limit of the older `rebuild-refs`.** `rebuild-refs` of an older build deletes the `scope` rows of `refs_forms_owed`. The description says so, and the code of the older build agrees (`goneSourceOwed` in `refs/rebuild.go`). A link is lost only if three things meet: somebody runs that command from an older build during the roll, a question is written while it runs, and every older server stops before it reads its own copy of the row. `rebuild-refs` of the new build makes the link again. My recommendation: accept this as it is, and record the decision here. No decision was found on this issue.

## What was not checked

- Nothing was run here. `ci` at this head was still running at 13:44Z on 2 January.
- There was no structure audit (`thermonuclear-code-quality`).
- No check result of this issue was judged, tester-8's pass on `c-values-kept` at this head included.
- The runs that the description names were not opened.
