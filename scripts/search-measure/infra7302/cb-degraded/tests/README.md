# cb-degraded behavior evidence

The harness is pinned to search head `cec62c7d00bba768f7f602e178f810bfc998d88e`.
It adds measurement files only; it copies, edits and weakens no production test or fixture.

`names.txt` selects all seven named behavior tests for the initial positive run.
The source bindings under `packages/envoy/internal/dispatch/api/` are:

| Test | Source |
| --- | --- |
| `TestEachDegradedReasonAndCauseIsOnTheRecordAndTheCounter` | `search_degraded_marks_test.go:135` |
| `TestAFilteredDocumentOrCommentArmChoosesItsPathByCountAndMarksBudgetLoss` | `search_meaning_filtered_path_test.go:22` |
| `TestFilteredSliceUsesRemainingDeadlineShare` | `search_meaning_filtered_budget_test.go:397` |
| `TestFilteredPassAndExactReadTimeoutsRecover` | `search_meaning_filtered_budget_test.go:506` |
| `TestFilteredSlicesShareOnePreparationPass` | `search_meaning_filtered_budget_test.go:638` |
| `TestFilteredFallbackCannotRefreshItsAllowance` | `search_meaning_filtered_budget_test.go:725` |
| `TestFilteredSearchAdmissionCoversBothKindsAndReleases` | `search_meaning_filtered_admission_test.go:105` |

`controls.tsv` uses `cb-totals/run.sh`'s five-column format.
Its 27 patches run separately, never combined.
`coverage.tsv` maps every control a–u; l stays in `../s2/launch.sh` with `../s2/controls/pass-drops-project.patch`, and m stays in `../request-line/launch.sh` with `../request-line/controls/m-line-drops-cause.patch`.
Those two measurements are not replaced by behavior tests and are not claimed by this launch.

`rows.tsv` adds the prescribed subrow selectors, expected positive-row counts and assertion expressions.
The row counts come from the source: two kinds, four filters, two ordinary scopes; the missing-index fixture adds FNEAR as a third scope.
Both timeout connections and both budget scopes are required where the test provides them.
Every matched row must have its own positive RUN/PASS, then its own mutant RUN/FAIL and its own assertion.
The admission test stops after a failed phase, so cancellation-early-release and error-early-release use separate planted heads.
The error-only variant preserves cancellation cleanup and releases early only for a PostgreSQL statement error.
The cause-dropping mutation requires all eleven answered rows with a cause.
The mixed row must report the reversed `graph_held` cause instead of `graph_cold`.

## Explicit control selection

The shared runner selects each patch's distinct top-level roots from column four of `controls.tsv`.
It runs only those roots under the mutation, then restores and reruns that same subset.
All seven initial positive roots, all 27 separate controls and all 183 prescribed witness rows remain required.
The prescribed row selectors' roots must equal the affected roots of their patch.

`verify-rows.py` accepts `--control-selection=all|affected`.
The default is `all`, which requires all seven roots under every mutation.
Use `all` explicitly for retained all-seven-per-control artifacts.
The wrapper passes `affected` for the current runner.
Neither mode guesses its selection from missing results.
The selected mode is retained in `rows.json` and `rows.md`.

In `affected` mode, each selected root and every executed descendant needs exactly one RUN and one terminal PASS or FAIL.
A prescribed witness additionally needs its own positive RUN/PASS, mutant RUN/FAIL and matching failure assertion.
A missing affected root or witness, duplicate, skip, unknown test or executed unaffected root fails the evidence.
Unexpected roots are still checked for genuine assertion failures; their failure evidence is not discarded.
An unselected shard may list unaffected roots in its full census without becoming selected for this patch.
It is accepted only with no executed tests, its own full census, its own completed FAILED Bazel status and the API package's genuine no-completed-test diagnostic in its own log.

`run.sh` invokes the existing named API runner, which queries all API shard targets and retains their raw logs, shard census and command exits.
The parent-owned `cb-totals/local-mutation.sh` records each source-isolated, unattached local commit and its tree, diff and pack without moving HEAD or refs or pushing it.
The wrapper preserves the shared runner's nonzero exit and records both the runner and row-verifier exits.
`verify-rows.py` additionally rejects skipped, incomplete or duplicate results, non-test Bazel exits, absent shard output, restoration failure and unrelated assertion failures.
An empty shard's census must select none of the roots required by the chosen mode for that patch.
Compile/provision failures, panics, race reports and watchdog failures are not caught controls.
`summary.md`, `rows.md`, `rows.json`, `steps.tsv`, mutant source artifacts and all shard logs are retained under `/work/out/tests`.

The shared runner also checks the restored checkout against the pinned head before and after rerunning the affected roots.
Each restored proof retains its selected names, command, raw exit, logs, census, identity checks and separate summary.
Its tests need their own RUN/PASS in their dealt shards, with no selected-test or subtest skips.
The combined runner verdict requires the initial positives, mutations, raw exits, source restoration and every restored proof.
The row verifier supplements that verdict; it does not replace restored-positive proof.

## Parent validation

Run the focused offline checks only after all source writers stop, under the parent's pod lock.
They run no production suite.

```bash
HARNESS=/legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-degraded/tests
flock /legion/scratch/tmp/pod.lock bash -s -- "$HARNESS" <<'SH'
harness=$1
bash -n "$harness/launch.sh" "$harness/run.sh" || exit "$?"
python3 -c 'import ast,sys; from pathlib import Path; [ast.parse(Path(p).read_text(), filename=p) for p in sys.argv[1:]]' "$harness/verify-rows.py" "$harness/verify-rows_test.py" || exit "$?"
PYTHONDONTWRITEBYTECODE=1 python3 "$harness/verify-rows_test.py" -v
SH
```

The synthetic cases exercise both selection modes, incomplete and extraneous results, prescribed descendants, failure attribution and per-shard empty evidence.
They do not establish native assertion reachability.
Check every unchanged control patch against the integrated source head before proposing a native run.

The parent supplies the pushed measurement commit containing this directory and the shared runner/helper.
The launcher requires an explicit `RUNNER_SHA256` matching the reviewed deployment runner; it has no guessed or stale default.
The approved runner currently has digest prefix `509b7a52`; use the full digest from that review, not a digest read without review.
The native class, API runner resource limits and longest existing named-control launch deadline are unchanged.
Before native use, the parent must bind both wrappers to the integrated final source head and record the measurement identity, rendered route and forecast for approval.
The pinned source above is not a replacement for that final-head binding.

```bash
export HEAD_REF=cec62c7d00bba768f7f602e178f810bfc998d88e
export MEASURE_REF=THE_PUSHED_MEASUREMENT_COMMIT
export RUNNER_SHA256=THE_REVIEWED_FULL_509b7a52_DIGEST
bash scripts/search-measure/infra7302/cb-degraded/tests/launch.sh --dry-run
bash scripts/search-measure/infra7302/cb-degraded/tests/launch.sh
```

After unpacking artifacts into a writable copied view, select the execution contract explicitly when rereading rows without rerunning native tests:

```bash
python3 scripts/search-measure/infra7302/cb-degraded/tests/verify-rows.py /path/to/copied/affected/tests "$HEAD_REF" scripts/search-measure/infra7302/cb-degraded/tests --control-selection=affected
python3 scripts/search-measure/infra7302/cb-degraded/tests/verify-rows.py /path/to/copied/all-seven/tests cec62c7d00bba768f7f602e178f810bfc998d88e scripts/search-measure/infra7302/cb-degraded/tests --control-selection=all
```

The verifier writes `rows.json` and `rows.md` into that view; do not point it at retained originals.

The separate existing measurement commands for l and m, after their source owners' validation, are:

```bash
INFRA7302_S2_SCALE=1x bash scripts/search-measure/infra7302/cb-degraded/s2/launch.sh --dry-run
INFRA7302_S2_SCALE=1x bash scripts/search-measure/infra7302/cb-degraded/s2/launch.sh
bash scripts/search-measure/infra7302/cb-degraded/request-line/launch.sh --dry-run
bash scripts/search-measure/infra7302/cb-degraded/request-line/launch.sh
```

Syntax, synthetic cases and patch application do not establish a native behavior verdict.
Native execution uses only the approved external named-API route.
