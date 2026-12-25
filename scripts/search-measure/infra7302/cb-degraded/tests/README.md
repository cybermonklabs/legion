# cb-degraded behavior evidence

The harness is pinned to search head `cec62c7d00bba768f7f602e178f810bfc998d88e`.
It adds measurement files only; it copies, edits and weakens no production test or fixture.

`names.txt` selects all seven Verification v66 names unchanged.
No planned-name substitution is needed at this head.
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
The retained old proof/control directories named in the assignment were absent in this workspace; the patches bind directly to the final head's source.

`rows.tsv` adds the prescribed subrow selectors, expected positive-row counts and assertion expressions.
The row counts come from the source: two kinds, four filters, two ordinary scopes; the missing-index fixture adds FNEAR as a third scope.
Both timeout connections and both budget scopes are required where the test provides them.
Every matched row must have its own positive RUN/PASS, then its own mutant RUN/FAIL and its own assertion.
The admission test stops after a failed phase, so cancellation-early-release and error-early-release use separate planted heads.
The error-only variant preserves cancellation cleanup and releases early only for a PostgreSQL statement error.
The cause-dropping mutation requires all eleven answered rows with a cause.
The mixed row must report the reversed `graph_held` cause instead of `graph_cold`.

`run.sh` invokes the existing named API runner, which queries all API shard targets and retains their raw logs, shard census and command exits.
The parent-owned `cb-totals/local-mutation.sh` records each source-isolated, unattached local commit and its tree, diff and pack without moving HEAD or refs or pushing it.
The wrapper preserves the shared runner's nonzero exit and records both the runner and row-verifier exits.
`verify-rows.py` additionally rejects skipped, incomplete or duplicate results, non-test Bazel exits, absent shard output, restoration failure and unrelated assertion failures.
An empty shard is accepted only with its own no-completed-test diagnostic and a census selecting none of these tests.
Compile/provision failures, panics, race reports and watchdog failures are not caught controls.
`summary.md`, `rows.md`, `rows.json`, `steps.tsv`, mutant source artifacts and all shard logs are retained under `/work/out/tests`.

## Parent validation

No checks or Jobs were run while preparing these files.
The following commands are proposed for the parent, after all source writers stop.
They run no production suite in the issue pod.

```bash
cd /legion/scratch/tmp/measure-branch
for script in scripts/search-measure/infra7302/cb-degraded/tests/{launch,run}.sh; do bash -n "$script" || exit "$?"; done
python3 -c 'import ast; from pathlib import Path; ast.parse(Path("scripts/search-measure/infra7302/cb-degraded/tests/verify-rows.py").read_text())'
for patch in /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-degraded/tests/*.patch; do git -C /legion/scratch/tmp/ws-search-r5 apply --check "$patch" || exit "$?"; done
```

The parent supplies the pushed measurement commit containing this directory and the shared runner/helper.
The launcher requires an explicit `RUNNER_SHA256` matching the reviewed deployment runner; it has no guessed or stale default.
The approved runner currently has digest prefix `509b7a52`; use the full digest from that review, not a digest read without review.
The native class, API runner resource limits and longest existing named-control launch deadline are unchanged.

```bash
export HEAD_REF=cec62c7d00bba768f7f602e178f810bfc998d88e
export MEASURE_REF=THE_PUSHED_MEASUREMENT_COMMIT
export RUNNER_SHA256=THE_REVIEWED_FULL_509b7a52_DIGEST
bash scripts/search-measure/infra7302/cb-degraded/tests/launch.sh --dry-run
bash scripts/search-measure/infra7302/cb-degraded/tests/launch.sh
```

Once the runner artifacts have been unpacked, the parent can re-read the same row evidence without rerunning the tests:

```bash
python3 scripts/search-measure/infra7302/cb-degraded/tests/verify-rows.py /path/to/unpacked/tests cec62c7d00bba768f7f602e178f810bfc998d88e scripts/search-measure/infra7302/cb-degraded/tests
```

The separate existing measurement commands for l and m, after their source owners' validation, are:

```bash
INFRA7302_S2_SCALE=1x bash scripts/search-measure/infra7302/cb-degraded/s2/launch.sh --dry-run
INFRA7302_S2_SCALE=1x bash scripts/search-measure/infra7302/cb-degraded/s2/launch.sh
bash scripts/search-measure/infra7302/cb-degraded/request-line/launch.sh --dry-run
bash scripts/search-measure/infra7302/cb-degraded/request-line/launch.sh
```

No production defect was established by this source-only assignment.
Patch application, actual assertion attribution and the runtime verdict remain for the parent's checks.
