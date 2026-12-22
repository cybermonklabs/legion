# Controls of the structural-carry rows

Each patch takes one mechanism away, from the judge in `../structural-carry-collab.test.ts` or from the package's `src`, as the paths in the patch say (`control-carry-v0n`: the plugin passes no `frameDeleted` to `planCarry`; `bxb-pairs-by-content`: `explainLogged` pairs a logged character with an equal letter of the element by content, not by its own item).
A control holds where every row its pattern names fails with the patch applied.
From the repository root:

```sh
git apply packages/proof-editor/tests/controls/<id>.patch
(cd packages/proof-editor && bun test --timeout 47000 --preload @legion/test-fixtures/row-deadline tests/structural-carry-collab.test.ts -t '<pattern>')
git apply -R packages/proof-editor/tests/controls/<id>.patch
```

| Control | Rows it names (the `-t` pattern) |
|---|---|
| control-lost | `seed 8, two writers\|seed 100 loses\|seeds 70 and 265\|seed 37, with a third\|a name read more often than the record allows` |
| control-extra | `seed 1466 records\|seed 2 reads a letter` |
| control-order-carried | `a hard break Bob.s page carries stands\|the copy.s letters main keeps stand` |
| control-order-copy | `the copy.s letters main keeps stand` |
| control-split-order | `the copy.s letters main keeps stand` |
| control-mixed | `the copy.s letters main keeps stand\|a hard break Bob.s page carries stands` |
| control-typed | `a letter of the typist or a third writer that Alice copied` |
| control-either | `seeds 1334 and 1312` |
| control-unplaced | `the items main holds that the carry did not place stand in main\|seed 1119 reads\|seed 1439, with` |
| control-diffplace | `seed 1288: Carol` |
| control-eitherrecord | `a carried run and the items its writer never saw\|seed 118 reads` |
| control-write | `an item the carry.s write record names holds` |
| control-equal-letters | `seed 1166 reads` |
| control-looks-run | `a look other than the run` |
| control-break-places | `a hard break Bob.s page carries stands` |
| control-pairs | `an eighth-case pair neither\|seed 1166 reads` |
| control-checked | `an eighth-case pair neither\|seed 1 finds` |
| control-the-carry | `seed 8, two writers\|a carry that does nothing blocks` |
| control-nodes-by-place | `seed 1466 records` |
| control-rewrite | `seed 70, with nothing before the answer, reads the letters` |
| control-comeback | `seed 2 reads a letter\|a letter the record deletes comes back once` |
| control-gap | `seeds 614 and 527 read Carol\|seed 755 reads Bob\|stands there only before the whole gap` |
| control-adjacent | `seed 8, two writers\|seed 100 loses\|seed 1466 records` |
| control-split-looks | `a copy letter no recorded edit` |
| control-look-rule | `seed 26 finds\|a look other than the run\|touched keeps its look\|a copy letter no recorded\|an item main lacks is taken` |
| control-edited | `a copy item that a recorded edit` |
| control-comeback-judging | `a letter the record deletes and holds` |
| control-no-marker | `seeds 1257 and 1346\|seeds 37 and 41, marker off\|under the no-marker reading` |
| control-record-looks | `seed 1288: Carol` |
| control-stretch-looks | `on a letter of a stretch` |
| control-rewritten-edits | `seeds 1051 and 1128 read a letter of the copy` |
| control-rewritten-stretches | `seeds 977 and 784 read a carried item\|the carried items in their own order` |
| control-thirteenth-places | `seed 34 reads` |
| control-stated-losses | `seed 587 loses` |
| control-runs-main | `seed 1238 loses` |
| control-third-order | `seed 1006 reads\|seed 631 reads a break` |
| control-rest-copy | `seeds 931 and 574 read Carol\|seed 809 reads Carol\|the fourth case.s rest after its copy is the typist` |
| control-looks-main | `seed 373 reads the seed.s d o0` |
| control-twice | `seed 260 reads o0` |
| control-carried-place | `a carried letter away from its place\|seed 631.s break 2` |
| control-carried-beside | `a carried letter away from its place` |
| control-class-six-writer | `class 6 names Carol.s letters` |
| control-class-six-reads | `class 6 names Carol.s letters` |
| control-class-six | `a named finding of class 6` |
| control-two-writer-seeds | `class 5 names an order worse than main on a two-writer seed` |
| control-class-three-relay | `class 3 names a third writer` |
| control-class-three-frames | `class 3 names a third writer` |
| control-class-three-live | `class 3 names a third writer` |
| control-comeback-class | `seed 538.s extra b is o5` |
| control-comeback-unnamed | `seed 538.s extra b is o5` |
| control-comeback-deleted | `seed 538.s extra b is o5` |
| control-comeback-edit | `seed 538.s extra b is o5` |
| control-comeback-reads | `seed 538.s extra b is o5` |
| control-comeback-count | `seed 538.s extra b is o5` |
| control-comeback-kinds | `seed 646, its own delivery: its entry relabelled\|seed 538.s extra b is o5` |
| control-at-end-surfaces | `seed 646.s line\|seed 1334, its own delivery: its entry relabelled` |
| control-at-end-order | `seed 646.s line` |
| control-match-verdict | `with one item, the kinds, the verdict` |
| control-match-reads | `with one item, the kinds, the verdict` |
| control-marker-off-line | `one class names a line only` |
| control-match-items | `with one item, the kinds\|names its findings on exactly their surfaces` |
| control-match-kinds | `with one item, the kinds` |
| control-match-class | `relabelled to another class` |
| control-class-range | `which no class names for its extra c` |
| control-table-param | `with the six live-letter entries taken out\|with one item, the kinds\|relabelled to another class\|which no class names for its extra c\|names its findings on exactly their surfaces` |
| control-emptied-table | `a named finding of class\|a named finding, a deleted letter\|seed 1307 reads o2 once\|seed 631 reads a break\|seed 742 reads Carol\|seed 1166 reads, in the run\|seed 235 reads Carol\|seed 538.s extra b is o5\|seed 646.s line` |
| control-order-as-at-main | `one class names a line only` |
| control-typed-before | `seed 28 loses Alice` |
| control-late-delete | `which Carol deleted and whose delete reached` |
| control-tie | `seed 931: Carol.s page carried` |
| control-reference | `seed 60, a reconnect` |
| control-write-family | `an item the carry.s write record names holds\|seeds 496, which\|seed 700, .*a named finding` |
| control-writers-again | `seed 34 reads\|seed 1307 reads o2 once\|seed 260 reads o0\|seeds 1334 and 1312` |
| fix-A | `an item the record names no letter of stands in` |
| fix-B1 | `a name read more often than the record allows` |
| fix-B3 | `a letter the record deletes comes back once` |
| fix-late | `which Carol deleted and whose delete reached` |
| fix-C3 | `touched keeps its look against the run` |
| fix-C4 | `an item main lacks is taken into main` |
| fix-D1 | `a hard break Bob.s page carries stands\|seed 118 reads` |
| fix-D2 | `whichever of the pair.s items the comparison names` |
| fix-D3 | `stands there only before the whole gap` |
| fix-D4 | `the fourth case.s rest after its copy is the typist` |
| fix-D5 | `the carried items in their own order: y and z` |
| fix-E | `an eighth-case pair neither of whose\|seed 1166 reads` |
| fix-G | `beside a third writer or the Undo, an order pair stands under that family only where` |
| fix-S1 | `seed 587 loses\|seed 1238 loses\|seed 1001 reads\|seed 1166 reads\|seed 700, .*a named finding\|seed 1249, its own delivery, a named finding\|seed 235 reads` |
| fix-S2 | `seed 70, with nothing before the answer, reads the letters` |
| fix40-nomarker | `seeds 37 and 41, marker off\|under the no-marker reading an item a typist` |
| fix40-order | `the items main holds that the carry did not place stand in main\|seed 1119 reads\|seed 1439, with\|a letter of the typist or a third writer that Alice copied\|third writer touched, which the carry did not place` |
| fix40-mixedsegments | `a pair that holds an item the carry placed keeps\|seed 1249, its own delivery, a named finding` |
| fix40-mixedplaced | `a pair that holds an item the carry placed keeps` |
| fix40-either | `a carried run and the items its writer never saw\|seed 118 reads` |
| fix40-diffplace | `seed 1288: Carol\|seed 295: Carol` |
| fix40-write | `an item the carry.s write record names holds` |
| fix-H2 | `a hard break Bob.s page carries stands, with its label` |
| fix-H3 | `where the carry.s write of a copy letter reads before` |
| fix-H4 | `a letter Bob typed that the record deletes and holds no entry` |
| fix-H5 | `seed 183: on every surface` |
| fix-paste | `an item Carol.s edit reused vouches for none\|seed 861, its own delivery, a named finding of class 5` |
| fix-S3own | `in the third-writer order no item vouches for its own pair\|seed 631 reads a break\|a carried letter away from its place` |
| fix-S7 | `an order finding against the run with no structural edit lists only` |
| fix-carolsame | `a letter Carol typed vouches for no letter of the same edit\|seed 1023 reads` |
| fix-pairs | `seed 235 reads Carol` |
| control-carry-v0n | `seed 37, with a third writer, carries\|in dcc Alice types b.*gets Alice.s writes (on her reconnect\|in one merged frame, through the room relay)` |
| bxb-pairs-by-content | `Bob deletes the first b, Carol deletes the break` |
| rewritten-over-dropped | `seed 28 needs seventh\|seed 332 needs rewritten over` |
| retyped-dropped | `seed 1088 needs retyped\|a drop through unlike of the letter Bob typed again` |
| copy-look-live | `in cbc Bob deletes b; Alice, stale, Tabs, then types an emphasized b before her copy of it` |
| live-look-after-collected | `306.s shape\|976.s shape\|seed 306 needs formats rewritten\|seed 1008 needs formats rewritten` |
| live-look-and-deleted-formats-certain | `Carol unbolds her copied a` |
| equal-neighbour-by-place | `seed 66 needs equal neighbour` |
| two-runs-one-dispatch | `structural edit seed 332$` |
| carry-parts-own-undo-steps | `two runs, (shared\|local) undo` |
| hand-over-off | `in xyazw Bob deletes a, then y, then z, beside a stale move of the item up as a cut and a paste, .* first, through the (sender\|room) relay` |
| hand-over-and-embedding-off | `in xyazw Bob deletes a, then y, then z, beside a stale` |

## Rows of `tests/no-carry-reports.test.ts`

Each patch here changes the package's `src`; run its rows with `bun test --timeout 47000 --preload @legion/test-fixtures/row-deadline tests/no-carry-reports.test.ts -t '<pattern>'` from `packages/proof-editor`.

| Control | Rows it names (the `-t` pattern) |
|---|---|
| report-every-read-alone | `SyncStep1 and Alice.s frame only types a letter\|writes no marker and Alice.s frame only types a letter` |
| report-without-enabled | `at the bound, and at the SyncStep2 of an answer with no marker` |
| withheld-for-nothing | `so the guard has nothing to withhold` |
| report-any-replaced | `Alice.s frame deletes a plain paragraph` |
| planned-format-items | `Bob holds only format items in the item Alice moves` |

## Rows of `tests/answer-series.test.ts`

Each patch here changes the package's `src`; run its rows with `bun test --timeout 47000 --preload @legion/test-fixtures/row-deadline tests/answer-series.test.ts -t '<pattern>'` from `packages/proof-editor`.

| Control | Rows it names (the `-t` pattern) |
|---|---|
| fallback-each-frame | `answers a window.s fallback once` |

## Rows of `tests/item-repair-deletes.test.ts`

Each patch here changes the package's `src`; run its rows with `bun test --timeout 47000 --preload @legion/test-fixtures/row-deadline tests/item-repair-deletes.test.ts -t '<pattern>'` from `packages/proof-editor`.

| Control | Rows it names (the `-t` pattern) |
|---|---|
| repair-delete-deliberate | `is no deliberate delete` |
| build-repair-deliberate | `the item the build deletes as it draws them` |
| redraw-merge-deliberate | `moves out of Alice.s own text` |
