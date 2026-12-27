# Counts measurement source inputs

These measurement sources bind candidate `c868f4e02a7504849347211669b8cc5434f95c91`, tree `957bce817b417962e3c5df6bae7a6f6d2e226d19`, to comparison base `fa18db0911a5b7fe10cacd4da171d102683ea60b`, tree `0b3ed02045f9f6056b117b244aaa3ddbbd820d91`.

## Operator records

`operator/testdata/operator_lines_measurement_test.go` adapts the recovered `TestMeasureSearchWordCountsOperatorLines` with its original recorder, production loop and fake wait clock.
It records the populated, listed fixture before the goroutine starts.
It then records initial completion, empty and stable empty looks, pending trigger relist plus manual recount, completion, and empty and stable empty looks again.
The fake clock stays armed during each observation.
Every observation reads project/list/cursor/relist state, stored words and the independent covered-row aggregate in a repeatable-read, read-only transaction.
The manual recount calls list work; no direct store-fill call replaces the loop.
The reader checks real structured log attributes beside stored state, not authored sentence equality.

The original operator blob is `d3769b76e894a351ef7d06c44bb455cf9b97c549` at measurement commit `a1af3e917d49251767ada43bda6e49d050d1af3f`.
The separate recovered release-worker blob, `7d5e05d8c0d7d9503a917b2a58bb4a66aa649774`, pins an older release and remains reference material only.

## Base worker

The configurable-base measurement and two-build harness remain the execution path.
Head migration precedes the head fixture, the head stops before four source-table edits queue, and only the base runs while its worker drains those edits.
The base and head identities come from the harness and health endpoints.
Count-changing before/after snapshots, source/search-vector equality, queue contents, listing/cursor/relist rows and fill state remain recorded.
Queue-detail and edited-vector reads now use the same repeatable-read transaction as each count snapshot.
The positive reader additionally requires the stored and live counts to change after the base batch.
The existing release-before k control remains; only its source-context anchor and declared control identity are adapted.
Raw runtime exits retain precedence over reader verdicts.

The launcher rejects another head/base pair and checks source bytes against the future measurement ref.
It keeps the existing resources and deadlines.

## Measurement selection

`MEASURE_MODE` accepts `complete` and `counts-only`; an unset variable selects `complete`.
An empty or different value is refused before checkout, database or runner work.
The launcher passes the selected mode to the existing measurement script.
`two-build/placements.tsv` binds every copied Go source to its actual destination and reviewed SHA-256.
The six Go inputs live in adjacent `testdata/` directories because they use private symbols in their destination packages and are not standalone test packages.
`cb-keyword-upkeep/code-facts/main.go` is a standalone command and stays outside `testdata/`.
The operator destination is `packages/envoy/internal/dispatch/api/operator_lines_measurement_test.go`.

Complete mode keeps all six placements and the existing operator, base-build, index-swap, release-before, release-before-k, keyword-trigger, keyword-reader, code-facts and pg_repack-source workload.
Its output root remains `/work/out/infra7302-two-build`.
It requires the logs and nonempty output files of all its measurements; missing keyword-reader, index-swap or trigger output is not a pass.

Counts-only mode selects only operator, release-before and shared tagged two-build support.
It runs the same identity/base checks, operator measurement and reader, base build, release-before measurement and reader, and release-before-k control.
Its output root is `/work/out/infra7302-two-build-counts-only`, containing only `cb-counts-storage` and `cb-hidden-rows` measurement directories.
Both roots record `measurement-mode`, step exits, logs and line counts.
Neither mode changes the Go sources, readers, drain/count/build-identity oracles or controls.
The separate store project-only-move proof remains in `counts-proof/run-control.py`; it is not a measurement placement and neither mode runs it.
Counts-only results establish none of complete mode's index-swap, trigger, reader, code-facts or pg_repack obligations.


## Checks

`source-checks.py <candidate-checkout>` checks exact source objects, mutation application/reversal in a temporary directory and explicit synthetic reader fixtures.
Synthetic fixtures are reader tests, not database or operator evidence.
Go `test -c` compiles and links without running `TestMain`; `go test -run '^$'` can still run `TestMain` and is not a non-database compile substitute.

## Controls

`controls/controls.py` applies each patch of `controls/` to a copy of the head on its own, and reverses it.
Its named test must pass before, fail on the stored counts the control names, and pass again after.
`batch-locks-late.patch` and `recount-locks-late.patch` take the search items lock after the statement they serialize, and `update-ignores-project.patch` drops the update trigger's project move.
