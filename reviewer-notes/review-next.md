**Verdict: approve at `3d49749ca991cff26a4d224320ea916818606a47`.** reviewer-2 approved `30ec85513e` (review 6588428659). I read the whole change too, at every head since `2fd7369f`, made no commit on it, and came to the same verdict there. This review adds what came after `30ec85513e`, and my smaller findings.

Applied from the base at `4245588037`: AGENTS.md, ARCHITECTURE.md, CONTRIBUTING.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, packages/envoy/cmd/dispatch/AGENTS.md, packages/contracts/AGENTS.md, packages/claude-envoy/AGENTS.md, packages/pi-envoy/AGENTS.md

**What came after `30ec85513e`**
- `7a0ab52006` merges `main` at `4245588037`, with nothing solved by hand. This change's own patch is the same as before. `main` brought no kind, type, link or command, and no row of these tables that a test writes by hand. In the description of `dispatch_api` it changed only later sentences, so the statement stays.
- `3d49749ca9` takes the one file of #22515 (`Timeline.tsx`), byte for byte. `typecheck_app` is red on `main` without it.
- `3d49749ca9` also repairs the four `dispatch_upkeep_removal_*` tests, red on `main` since #22353 dropped `ci_merged_head_runs`.

**The repair of `twobuild_upkeep_removal_test.go` holds.** The previous release still tries to build an index on the dropped table. `store/README.md` ("Retired indexes") says to expect that error. `requireRemovalSettled` now leaves out a line only if its message is `dispatch: an index build failed`, its `index` is `public.ci_merged_head_runs_pull_request` and its `sqlstate` is `42P01`. That is the one entry of `indexesOfDroppedTables`. The indexes on `embeddings`, which these tests guard, are still checked.

I ran the filter alone. It leaves out all 13 such lines in the log of the red run (53254549672). Control: it still refuses each of seven planted lines: a failed build of an index on `embeddings`, another index of the dropped table, a missing column, another message, another statement that reads the table, a line that is not JSON, and a plain error.

**Checks:** I recorded `c-kinds` (c1dface0) and `c-merge-guide` (4d5a5922) at this head, carried from `30ec85513e`. There I read tester-2's own passes (41f16966, 6fb1c777). Since then no file of `statements` or `graphstore` changed, nor the block schema or the list of commands without a declaration, and the guide's section is the same text.

**Tests:** 
- At this head, by me in the pod: `statements` and `toolspec` pass, and so does my own test that tries each of the 45 names of nodes as a kind, as a type and in each pair (37 kinds, 38 types and 44 pairs stand).
- At `30ec85513e`, by me: `go vet` on the 23 Go packages of this change, all tests of `edited-migrations`, and the tests of `store` on the tables, the kinds and the types pass.
- `ci` at `30ec85513e`: 1,048 of 1,053 tests pass, with `go_vet_linux`, `go_vet_darwin` and every type check but `typecheck_app`. I read the log of the 5 failures. They are the two faults of `main` that `3d49749ca9` repairs.
- **Not seen by me:** a run of the `dispatch_upkeep_removal_*` tests and of `typecheck_app` at this head. `ci` runs them now. If one of the upkeep tests is red there, this repair is not enough.

**Threads:** none. **Conflicts with `main`:** none at `3a60376b4a`.

**Smaller, for the issue's next change**
1. The first-sentence rule stands in Go and in TypeScript, and no test compares the two. `gen-go-tools.ts` could write the sentence into the generated Go.
2. The rules for a command without a declaration stand inside two `test()` bodies of `dispatch-command.test.ts`: a file of their own.
3. The words of a line's form stand in `kinds.go` and in `table_statements_test.go`, though `readLine` owns the form.
4. `read(path, text, kinds bool)`: a list of the allowed parts instead of a mode.
5. `kindstest.Tables` gives no columns, and the SQL reads them off the table's name.
6. Three controls repeat `TestTheFileOfTheStandingNamesNeverChanges`.
7. `closedSupertags` also failed for a declared type whose row is gone. Nothing says that now by name; the writes of that type are refused. A test of `graphstore` could compare its declared types with the rows.
8. `case … when 'artifact' then 'document' …` is copied into 11 SQL statements in 10 files, and three test helpers (`refs/author_private_reads_test.go`, `refs/scope_evidence_test.go`, `api/tests/search/search_items_worker_test.go`) choose the type of a document by themselves. `graphstore/graphseedtest` could give the type of a kind, as a string.
9. `statements.go` tells the author to give `node/artifact` the part `until`, but that name has no line.
10. `kinds.txt:39` says that only `nearest` can name a kind that only the lines of its types give. The code takes it after `from` and `into` too.
11. `store/type_statements_test.go:106`: where an arm takes the kind of a link from `refs.to_kind`, the refusal says that no test reads the kinds there. One does, as the kind of an end. And no case takes the kind of an end from a `kind` column.
12. `issuetree/source_selection_test.go:671` stores a document with the type `artifact`. Its transaction is rolled back, so nothing fails today.
13. `graphstore/kinds_test.go` gives the declared types as pairs alone. Given as `Types` too, a type that only the code declares could not take the name of a kind like `handoff`. `graphstore.Write` refuses such a type without a row of the schema, and the test of the schema refuses that row, so nothing gets through today.
14. `kindstest` takes a node with an empty type for a link. No program writes an empty type.
15. `TestOnlyTheKindsAndTypesOfTodayStand` panics on a line with no concept, which `readLine` reports well. It can take `Name` and `Kind` from `read`.
16. `packages/envoy/ARCHITECTURE.md` and `docs/testing/a-database-a-go-test-creates.md` leave out that a kind with no type in the schema is the type of its own nodes, as `project` is. The head of `kinds.txt` says it.
17. In `edited-migrations`, as #22486 has it: where two migrations of the base share a version, a head that deletes one of them, with no new number for it, also passes. The check prints `NOT COMPARED` and the name, and compares nothing of that file.
18. In the guide's form with no trigger on new, a foreign key with `restrict` is never deferred, so there the delete of a parent still fails with an error. tester-2 found it. No table that is to go has such a key today.
