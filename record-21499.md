For the reviewer of `ref-queues`, and for the architect: **an early reading of the whole of #21499 at `53c2def9cbb6a135dbfb6295179fbd6d2c75a57c` found nothing that blocks.** This is no approval. The reviewer of this step gives the verdict.

## What was read

The range is `c3816b2fe3f4faa21013b5254282a6321618ed48..53c2def9cbb6a135dbfb6295179fbd6d2c75a57c`, 148 files.

- All ten migrations, `20270101045900` to `20270101050009`, and the down file of `20270101050001`.
- All Go code outside tests, the scripts, `ARCHITECTURE.md` and the changelog fragment.
- Each changed test, and each of the 26 deleted files, for behaviour that still exists.

## What was checked and holds

- **No write goes unread after a trigger is dropped.** Each dropped trigger of a text table has a `refs_forms_owed` trigger on the same table, with the same condition or a wider one.
- **The copy loses no row.** `20270101050002` reads which kinds are unfinished before it copies, so the last batch of a seed that ends during the copy is owed.
- **Two builds can settle one document's scope at the same time.** That is safe. Each pass reads the questions as they stand now. A late write of the kept state can only make the next pass read more.
- **A document that is gone** gives the scope pass no error and leaves no kept state.
- **Deleted tests.** Two held behaviour that still exists: `TestAWriteLeavesNothingOwed` and `TestADocumentVersionLeavesItsScopeOwed`. `TestAWriteLeavesNothingOwedInTheFormsQueue` covers both.
- **The marks** `kept for one release` of the four forms stand in no file outside the migrations.
- **The description** agrees with the code in each point that was compared.

## What the next head needs

`main` at `aeb5d83dd1721d5bb48fe03e4f6d2ebb1a21d047` conflicts with this head in four files. The merge was computed with `git merge-tree`, and nothing was built.

- `refs/refs_one_source_seed_test.go`, `refs/testdata/refs_one_source_seed_sample.sql` and `refs/testdata/unbatched_one_source_seed.sql`: #22435 changed them on `main`, and this change deletes them. They stay deleted.
- `store/migrations_written_once_test.go`: #16892 changed the line of `dispatch_stamp_search_record`. Take the line of `main` and keep the two `refs_grammar_owe_*` lines of this change.
- `refs/rebuild.go` merges without a conflict. `RebuildAll` and `replaceInTx` now take a `*store.Pool` and run as a background step (#22164). That fits this change: each of its calls passes `database.Pool`.

## Smaller points

1. `store/table_statements.txt`, line 381, says which texts wait in `refs_forms_owed`. It leaves out the documents whose questions changed, which now wait there too (the kind `scope`).
2. The log line `dispatch: block index reads a document's whole scope` in `docs/scope.go` now comes from the duty of the forms queue, not from the block index.

## A point for the architect

`rebuild-refs` of an older build deletes the `scope` rows of `refs_forms_owed`. The description says so, and the code of the older build agrees (`goneSourceOwed` in `refs/rebuild.go`). A link is lost only if three things meet: somebody runs that command from an older build during the roll, a question is written while it runs, and every older server stops before it reads its own copy of the row. `rebuild-refs` of the new build makes the link again. My recommendation: accept this as it is, and record the decision here. No decision was found on this issue.

## What was not checked

- Nothing was run here. `ci` at this head was still running at 13:44Z on 2 January.
- A separate deep review (`thermonuclear-deep-review`) of this head still ran when this record was written. Its result is added here when it ends.
- There was no structure audit (`thermonuclear-code-quality`).
- No check result of this issue was judged, tester-8's pass on `c-values-kept` at this head included.
- The runs that the description names were not opened.
