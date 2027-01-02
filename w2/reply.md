**My part of `second-wave` is on the branch `scratch/INFRA-10507-w2-refs`, at `@@W2@@`.** It stands on #21499's head and deletes the eight queues and `refs_one_source_seed_cursor`. @@RESULT@@

**Migrations**, eleven, numbered `20270102040000` to `040010`. Give them the final numbers, and put the release that holds #21499 in place of `legion-envoy-vNEXT`. It stands in the nine migrations that drop a table, and in `cmd/dispatch-seed/main.go`.

| Number | What it does |
|---|---|
| `040000` | Twelve functions owe their texts without naming the key's columns. `message_comments_make` no longer reads the eight queues. |
| `040001` | The key of `refs_forms_owed` becomes `(kind, id, rule)`. Each try waits at most 250 ms for its lock. |
| `040002` to `040010` | One table each: `refs_grammar_owed`, `block_grammar_owed`, `refs_decisions_forms_owed`, `refs_decisions_forms_seed_owed`, `refs_store_forms_owed`, `refs_result_forms_owed`, `refs_one_source_owed`, `refs_one_source_seed_owed`, `refs_one_source_seed_cursor`. |

**Stored functions**

- Written again: `document_blocks_owe_asks_added`, `_gone` and `_moved`; `refs_forms_owe`, `refs_forms_owe_version`, `refs_forms_owe_deleted`, and its four forms for the references of blocks; `refs_grammar_owe_version` and `refs_grammar_owe_ask_scope`, which now write `refs_forms_owed` alone.
- Written again since #11493 is on `main`: `message_comments_make`. It hands a message's row of `refs_forms_owed` over to its comment, with the rule of that row. `refs_forms_owe` keeps #11493's guard for copied posts.
- Deleted, in `040004`: `refs_decisions_forms_owe_inserted_comment_block_refs`.

**Lists that lost the nine names**

- In `internal/dispatch/store`: `row_security_classes.go`, `row_security_content.go` and its test, `row_security_open_role_test.go`, `store_test.go`, `table_statements.txt`. `testdata/standing_tables.txt` keeps the nine names, because it holds each name that ever stood.
- `packages/dispatch/e2e/reset.ts`.
- `sqlfunctions_generated.go` is a sorted list now, in a commit of its own. So a function that goes changes one line of it.

**Two things changed beside the tables**

- `dispatch-seed` needs the schema of the release that holds #21499, or a later one. It refuses an older schema before it writes a row.
- `card-questions.sh load` can run an older build, so it still looks for the nine tables and empties those that it finds.

**Tests**

- New: `TestAWriteOwesItsTextBesideTheRowOfALaterRule`. With the old key, a write leaves only the row of the later rule. With the new one, both stand.
- Changed: `TestTheFormsDrainPassesOverMoreStuckDocumentsThanOnePassTakes`. It now fails if the drain forgets its place in the queue, or waits the long time after a full batch. tester-8 found that no test of #21499 does.
- Repaired: a browser test on `main`, `unread-caret-remote.e2e.ts:133`. It read one person's page before the other person's letters had arrived.
- Deleted: `TestTextsThatWaitInThePreviousBuildsQueueAreReadAgain`. It needs a release from before #21499, and the floor excludes those by then.

**Before it merges:** the rollback floor is at the release that holds #21499. If `main` changes one of the functions of `040000` before then, take its change into that migration too. The changelog fragment is not written.
