# CensusProjection report (round 4): f-mirror (5) and f-migrations (M5a)

Status: NOT DONE. I stopped at the request budget. The code and both tests are written. Both tests went red in the pod, and both went green in the pod. The M5a control failed as it should. The lint "after" run finished: no analyzer's result changed. These are not done yet: the Job runs of the census row (red, green and four controls) and the nogo Job.
## Files changed (mine)

- `packages/envoy/cmd/dispatch/store_census_moved_test.go` (new): `TestTheStoreCensusCountsMovedPostsInTheirOwnClass`. It runs in `dispatch_test` through that target's `glob(["*_test.go"])`, so I made no BUILD edit. No list in the label map names this row. `dispatch_test` is also the target that holds the other census rows. By `shards.py` the row is in `//packages/envoy/cmd/dispatch:dispatch_test_shard_20`.
- `packages/envoy/internal/dispatch/graphcensus/census.go`: adds `movedClass` = `(c.node_kind is null and c.moved)`, a `projection.moved` count, `KindReport.CountsMoved` and `KindReport.Moved`, the count read in `censusOfKind`, and the line `census: store kind=comment moved_rows=<n> (...)`.
- `.../graphcensus/census_projections.go`: the comment kind's rows leave out `movedClass`, and its `moved` read counts that class.
- `.../graphcensus/census_authors.go`: `commentWriters` leaves out `movedClass`. The person kind (`commentWriterPeople`) and the session kind (`recordedSessions`) read it, and so do the backfill's session pass and the sizing's people and session counts, which share it.
- `.../graphcensus/projects.go`: `scopedRows` gets a `moved` column (`MOVED_CLASS`). A row of the class gets no project class and is no `is_row`. It adds `ProjectKindReport.Moved` and the line `census: project moved kind=comment rows=<n>`.
- `packages/envoy/internal/lint/internal/program/summarise.go` (Main approved): `readFieldSQL` reads each string field of a struct type of the package that a package-level composite literal fills, with the literals of the package-level constants that the value names. `readEffects` gives those literals, as `Projections`, to a function that reads the field (once per field). The effect: `store.tryCopyMovedPostsBatch`, which sends `step.sql`, holds the `comments` inserts of `movedPostsCopySteps` and of `movedRootlessComments`.
- `packages/envoy/internal/lint/projectionwrites/projectionwrites.go`: adds the `Unstated` type, the `UnstatedWriters` list (one entry, `internal/dispatch/store/moved_posts_copy.go#store.tryCopyMovedPostsBatch`, with its reason) and the `Census.UnstatedWriters` field. `tryCopyMovedPostsBatch` is added to `CommentsRowWriters`. An entry that `CommentsRowWriters` does not name is reported and covers nothing. A held write in a listed writer is not reported as uncovered. The package doc, the Analyzer doc and the Doc string are updated.
- `.../projectionwrites/projectionwrites_test.go`: the census gets the two store functions in `CommentsRowWriters`, plus `UnstatedWriters` (the batch function, and `main.uncovered`, which `CommentsRowWriters` does not name). It expects the line for `store.copyByHand`. The writer count goes from 3 to 5.
- `.../projectionwrites/testdata/.../internal/dispatch/store/moved_posts_copy.go` (new): a fixture with `copyStep{name, sql}`, `movedPostsCopySteps` (one literal step and one step from a constant), `tryCopyMovedPostsBatch` (reads `.sql`), `stepNames` (reads `.name` only, and holds nothing) and `copyByHand` (the same insert, inline).
- `.../projectionwrites/testdata/.../internal/dispatch/api/api.go`: a blank import of the store fixture, so the store fixture is in `cmd/server`'s closure.
- `.../projectionwrites/testdata/.../cmd/server/main.go`: the want for `unlistedComments` changes from "3 writers" to "5 writers". The want on `func uncovered` is new.
- `docs/site/src/content/docs/dispatch/server/store-census.md`: two paragraphs on the class (`moved_rows`, and `census: project moved`).

`cmd/dispatch/BUILD.bazel` is not edited.

## Checks run

### M5a: `TestEveryHeldWriteIsCoveredByAStoreWrite`, in the pod through slot.sh

- Red 1 (fixture, old analyzer): `--- FAIL`. The rule reported `projectionwrites.CommentsRowWriters names internal/dispatch/store/moved_posts_copy.go#store.tryCopyMovedPostsBatch, and the rule finds no statement there`. The old rule did not read package-level SQL.
- Red 2 (after the program change, before `UnstatedWriters`): `--- FAIL`. The rule reported `moved_posts_copy.go:11` and `moved_posts_copy.go:14: insert into comments inside store.tryCopyMovedPostsBatch, which no store write reaches`. `stepNames` was not reported.
- Green: `--- PASS: TestEveryHeldWriteIsCoveredByAStoreWrite (2.65s)`, then `ok github.com/sjawhar/envoy/internal/lint/projectionwrites 2.666s`.
- Control, with the list keyed by package alone (`/legion/scratch/tmp/impl/merge2/controls/projectionwrites_unstated_by_package.patch`, a diff against the green file): `--- FAIL`. The expected line `insert into comments inside store.copyByHand, which no store write reaches` was missing, so the other function passed. I restored the file afterwards (cmp equal).
- Lint packages before the program change (55 packages, one at a time through slot.sh, `/legion/scratch/tmp/tmp.zlpBg8JIHO/lint-before.txt`): every package passed except projectionwrites (red 1) and `testsleep` `TestList` ("TEST_SRCDIR or TEST_WORKSPACE is unset", which needs bazel). After the program and projectionwrites changes (`lint-after.txt`): every package passed, projectionwrites and messagetables among them, except the same `testsleep` `TestList`. No analyzer's test result changed apart from projectionwrites, which went from red to green.
- nogo: not run. Note: projectionwrites runs only in root passes (`program.IsRoot`: a main package or a package with test files). So nogo over the library `//packages/envoy/internal/dispatch/store:store` runs the other analyzers, but projectionwrites reports nothing there. My proposed Job: labels `//packages/envoy/internal/dispatch/store:store` and `:store_test`, with `BAZEL_ARGS='--run_validations'` and `FILTER='^TestNoSuchTestRuns$'`, so the test archive, which is a root, is vetted and no test runs.

### f-mirror (5): `TestTheStoreCensusCountsMovedPostsInTheirOwnClass`

The test's body ran in the pod as a scratch copy in `graphcensus_test`. The scratch copy had shims for `census`, `copiedPostsBase`, `migrateSQL`, `migrateRead` and `backfillJoinedWrite`. I have now deleted it.

- Red (before the change): `--- FAIL (27.68s)`. There was no `moved_rows` line and no `project moved` line; `missing=4`. The moved posts `...e01` and `...e02` were read as "the row names no node". It also read `person census-mover` and `session census-moved-session` as "the row names a node the store does not hold". The moved posts were project findings. Without the two rows, the census exited 1.
- Green (after the change): `--- PASS: TestTheStoreCensusCountsMovedPostsInTheirOwnClass (13.49s)`, then `ok .../graphcensus 24.297s`.
- One change came from the red run: the disagreeing moved row (`...e05`) is a project `missing` finding too. The project census keys a comment by `c.id`, not by `node_address`. So the test now expects `missing=2` and incomplete lines for exactly the two rows the test wrote.
- Job red, first attempt: `censusproj-red`, run `gs://<build-bucket>/out/legion/20261224T132033Z-73716c980e11-e144`. It did not build: `store_census_moved_test.go:200:6: storeCensusOf redeclared in this block` (`decision_census_test.go:62` has a helper of that name), so the run is no red. I renamed my helper to `movedCensusReport` (gofmt clean). No other name of the file appears in any other test file of cmd/dispatch, whatever its tag. Re-run it: rebuild the patch with `bash /legion/scratch/tmp/tmp.zlpBg8JIHO/mkpatch.sh /legion/scratch/tmp/tmp.zlpBg8JIHO/census-red.patch packages/envoy/cmd/dispatch/store_census_moved_test.go packages/envoy/internal/lint/internal/program/summarise.go packages/envoy/internal/lint/projectionwrites` (run from the repo root; this leaves out the graphcensus files), then run `FILTER='^TestTheStoreCensusCountsMovedPostsInTheirOwnClass$' bash run-alone.sh 73716c98… <name> /legion/scratch/tmp/tmp.zlpBg8JIHO/census-labels.txt <patch>`. The labels file holds `dispatch_test_shard_20`.
- Job red (`censusproj-red2`, run `gs://<build-bucket>/out/legion/20261224T134215Z-73716c980e11-b6fb`). Patch `/legion/scratch/tmp/tmp.zlpBg8JIHO/census-red.patch` (the copy pass list, my test and my lint paths, no graphcensus file; it applied at 73716c98, 107 files). Label `//packages/envoy/cmd/dispatch:dispatch_test_shard_20`; shards.py gives shard 20 both untagged and with `GOTAGS=race`. Result: `build exit=0`, `dispatch_test_shard_20 FAILED in 19.1s`, `--- FAIL: TestTheStoreCensusCountsMovedPostsInTheirOwnClass (12.22s)`. The failures:
  - `:76`: no `moved_rows` line.
  - `:77`: no `project moved` line.
  - `:78`: `missing=4`.
  - `:86`: comment differences at `...e01` and `...e02` ("the row names no node"), plus a difference at `person census-mover` and one at `session census-moved-session` ("the row names a node the store does not hold").
  - `:98`: the moved posts are project findings.
  - `:104`: without the two rows the census exits 1.
- Job green (`censusproj-green`, run `gs://<build-bucket>/out/legion/20261224T140502Z-73716c980e11-fda7`). Patch `/legion/scratch/tmp/tmp.zlpBg8JIHO/census-green.patch` (the red patch plus the four graphcensus files and the docs page; it applied at 73716c98, 112 files). Result: `build exit=0`, `dispatch_test_shard_20 PASSED 11966 ms`, `--- PASS: TestTheStoreCensusCountsMovedPostsInTheirOwnClass (6.13s)`.
- Controls: each is the green patch with one `+` line changed (`checkpatch.sh`: each applies, and each differs from green in exactly one line), under `/legion/scratch/tmp/impl/merge2/controls/`:
  1. `census_1.patch`, `+const movedClass = \`(c.node_kind is null)\``. Job `censusproj-control1`, run `gs://<build-bucket>/out/legion/20261224T142947Z-73716c980e11-b5e5`: `build exit=0`, `--- FAIL: TestTheStoreCensusCountsMovedPostsInTheirOwnClass (8.63s)`. It fails at its claim: `:91: the census reads no difference at comment comment 7c0e5a10-6d1f-4b2a-9e33-1a2b3c4d5e04, want "the row names no node"`, and `:76`: `moved_rows=3` (the unmarked row counted in the class). The same run also failed `:77` (`project moved rows=3`), `:78` (`missing=1`) and `:98`.
  2. `census_2.patch`, `+const movedClass = \`(c.moved)\``. Job `censusproj-control2`, run `gs://<build-bucket>/out/legion/20261224T144800Z-73716c980e11-7b28`: `build exit=0`, `--- FAIL: TestTheStoreCensusCountsMovedPostsInTheirOwnClass (5.31s)`. It fails at its claim: `:91: the census reads no difference at comment comment 7c0e5a10-6d1f-4b2a-9e33-1a2b3c4d5e05, want "the row and its node disagree"`, and `:76`: `moved_rows=3` (the moved row that names a node counted in the class). The same run also failed `:77`, `:78` (`missing=1`) and `:98`, and `:114`: after the comment pass the census exits 1.
  3. in `projects.go`, `+		       false, MOVED_CLASS` becomes `false, false`
  4. in `census_authors.go`, drop `+ \` and not \` + movedClass` from `commentWriters`


## Lint and format checks

- gofmt -l on my Go files: clean.
- Leak check: `jjl diff --git -r @ <my paths> | grep '^+' | legion leak-check text diff` gave exit 0.

## Departures and doubts

- I changed `internal/lint/internal/program` (Main approved). Every analyzer built on program sees the new `Projections`, but only projectionwrites reads them. A function that holds such a literal now counts as having effects (`holds`).
- `commentWriters` is shared, so the backfill's session pass and the sizing's people and session counts also leave the class out. This keeps the documented rule that they read what the census holds. Control 4 therefore makes a session difference as well as a person difference.
- The pre-copy population is written in the test through the docs service, block-index ticks and `graphcensus.Backfill`. The ticks run the comment pass before any moved row exists. The copy then runs alone, and the person and session are held to a node only after `graphcensus.WriteOwedObjectNodes`.
