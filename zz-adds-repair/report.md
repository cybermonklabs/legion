# et-adds fixture repair and focused remote proof

The row-counter fixture is repaired. The frozen guard oracle is unchanged. No production fix is justified by the retained failure output: it omits the head oracle's exact failure. The parent has queued a full-output rerun on `753a0ceebfb94ca3482825d468755fe4e6e93609` and requested this handoff without waiting for it. No test pass is claimed for this repair.

## Changed files

The only working-copy change made by this worker is `packages/envoy/internal/dispatch/docs/edit_read_backs_hooks_test.go` in `/legion/scratch/tmp/et/ws/adds`.

- Line 18: change the shared table cell from `r` to `row-cell`.
- Lines 29–30: use `row-cell` as the row insert's quote and guarded block lookup.
- Lines 32, 39, 46, 53, 60, 67, and 74: preserve each expected stored document with that same fixture text substitution.

Every test name, operation kind, guarded/unguarded variation, expected parse count, failure assertion, and stored-document assertion remains. All seven cases remain, including the list whose spacing settles and the second operation that changes the Markdown. No assertions were weakened or removed.

`docs/guard_coverage_hooks_test.go` is byte-for-byte equal to production commit `8a9a52b2f0fc0abe6c6c142f3fe7961a11ec60b4`; SHA-256 is `f04ffa1bd0de8aef82549955f7ea663e4cb8461d0c2327fa88bcd44472c4a90a`. `prepare.py` enforces that equality. No production source, BUILD file, API source, changelog, shared queue, commit, branch, or other working tree was changed.

Files created under this report directory:

- `prepare.py`: builds the fixture patch, corrected tests-first patch, source snapshots, and source pins; checks the frozen oracle against the production commit.
- `check_patches.py`: checks patches using a caller-supplied private Git index; it never builds or tests.
- `repair.patch` and `files/packages/envoy/internal/dispatch/docs/edit_read_backs_hooks_test.go`: exact fixture repair and its resulting source.
- `first-commit.patch`: adds only the corrected counter test to et-seams `9884860aaac6a1217b1eb8f901d35ff8d0f3c8b4`.
- `controls/4-nothing-is-shared.patch`, `6-the-guard-refuses-at-once.patch`, `7-the-guard-runs-the-operations-again.patch`, and `8-a-preview-without-its-guard.patch`: copies of the existing controls, unchanged.
- `run.sh`: focused remote proof runner; prints commands and complete output, preserves individual logs under `/work/out/adds-repair`, checks expected failure signatures, and stops before controls if head fails.
- `base.txt`, `seams.txt`, `files.txt`, `oracle.sha256`, and `manifest.json`: source revisions and payload hashes.
- `progress.md` and this report: decisions and handoff.

## Diagnosis and source evidence

The row-counter failure is a fixture error, not evidence of duplicate production parses. The original `editedOnce` at `docs/edit_read_backs_hooks_test.go:18` contains `Intro.` and a table cell `r`. Quoting `r` matches both. The unguarded insert reaches `insertTarget` through `applyOperation` at `docs/edits.go:2166`; its quote has no occurrence. The guarded setup reaches `blockIDOfText` at `docs/edits_test.go:1770`, which calls `pmdoc.FindQuote(tree, text, nil, nil)` and requires a unique match. Thus both cases stop before the parse assertion at `edit_read_backs_hooks_test.go:113`. The existing row-insert test uses an unambiguous cell quote in `TestARowInsertTakesItsColumnsAlignment` at `docs/table_row_insert_test.go:95`. The repaired fixture follows that pattern.

Retained remote evidence, `/legion/scratch/tmp/legion-remote-test-20261229T113131Z-753a0ceebfb9-450c.log:128`:

```
CONTROL head-postgres: want pass, got fail (ran 151, skipped 0)
--- FAIL: TestAnEditParsesTheSameMarkdownOnce (5.15s)
    --- FAIL: TestAnEditParsesTheSameMarkdownOnce/an_added_row,_guarded=false (0.31s)
    --- FAIL: TestAnEditParsesTheSameMarkdownOnce/an_added_row,_guarded=true (0.32s)
```

Its exact refusal at line 140 is:

```
edit_read_backs_hooks_test.go:111: the edit answered {Applied:0 Changed:false Unchanged:[] Token: AddedAskBlocks:[] Written: UnguardedBlocks:[]}, operation 0: quote "r" matches 2 places; pass a zero-based occurrence, or quote more of the surrounding text
```

At line 143 the guarded setup fails with `find "r": "r" matches 2 places`. Other head counter cases did not fail. The same run reported pmdoc passing (`ran 18226, skipped 9`, existing optional corpus cases) and all 35 API cases passing with zero skips. Those earlier results remain untouched; this pack does not repeat those suites.

The head guard failure is unresolved. The outer log retains only `--- FAIL: TestOneRunCoversAGuardAsTwoRunsDo (13.63s)`. It does not retain a seed mismatch or the generator's final coverage counts. The old `controls.sh:19` discards `=== NAME`/`=== RUN` frames and prints only the first 30 remaining lines on failure, while unrelated warnings and dependency downloads can precede the oracle detail. Its `mktemp` output was not archived. The parent confirmed the missing output and queued a full-output rerun. Runtime alone does not distinguish a mismatch from the oracle's coverage thresholds, so production was not changed on that basis.

Source trace completed without edits:

- `coverByASecondRun` at `docs/guard_coverage_hooks_test.go:152` applies normally, then calls `requirePreconditionCoverage`; the frozen comparator at line 218 checks refusal words, unguarded removals, and resulting tree.
- `applyGuardedBatch` at `docs/edits.go:867` collects coverage before each operation, retains the first stamped collector error, lets the normal run finish, and gives a normal operation refusal precedence. `guardCoverage.collect` at line 811 delegates to `operationPreconditionBlocks`; replacements may parse through `rewrittenTypedBlock` and `readReplacementWith`, and removals may validate the current tree.
- `runBatch` at line 1720 predicts later footnote definitions, and `runBatchWithFootnotes` at line 1760 runs the validator and operation with that context. Exact guard failure output is required to select a cause in these paths.
- `readKept` at `pmdoc/readback.go:84` shares a successful parse only when Markdown matches exactly. The retained head output gives no parse-count failure in the other cases, so no sharing change was made.

The control-6 seed-4 mismatch in the old log belongs to the intentionally modified code, not the head. It returns a guard refusal for an insert at `start` instead of the later operation's schema refusal. It cannot diagnose the head failure. Controls 4 and 7 also contain the row fixture failure and must be judged again after head passes. Control 8 reported its intended preview refusal defect, but the focused pack repeats its baseline and control to keep the proof self-contained.

The old first-commit control was a broad reverse implementation patch with a stale deletion of `guard_coverage_test.go` and BUILD context. That obsolete filename had already become `guard_coverage_hooks_test.go`, so the reverse patch did not apply. The replacement starts directly at pinned et-seams and adds only the counter test. et-seams already owns `CountReadBacksForTest` and its instrumentation. No counter duplication, signature rollback, BUILD rollback, or frozen-oracle deletion is needed for a direct `go test` run.

## Proof pack command and expected outcomes

The parent should put `files/` over production commit `8a9a52b2f0fc0abe6c6c142f3fe7961a11ec60b4`, copy this pack under `zz-adds-repair/`, and use its existing rt-turn route and artifact capture. From that remote payload's repository root:

```sh
bash zz-adds-repair/run.sh
```

The runner requires the remote fixture's `DISPATCH_TEST_DATABASE_URL`; it uses no sessions database. `/work/out/adds-repair/*.log` retains complete output and the runner also prints each log without truncation. No remote runner or Job was launched by this worker.

Head command, from `packages/envoy`:

```sh
go test -tags testhooks -count=1 -timeout 60s -v ./internal/dispatch/docs -run '^(TestOneRunCoversAGuardAsTwoRunsDo|TestAnEditParsesTheSameMarkdownOnce)$'
```

Current result: NOT RUN on this repair. The guard oracle may still fail; the fixture repair does not assert otherwise. The runner stops before controls on a head failure.

Reached checks, each with `go test -tags testhooks -count=1 -timeout 60s -v ./internal/dispatch/docs -run <regex>`:

| Step | Regex | Expected outcome after a passing head |
| --- | --- | --- |
| Preview baseline | `^TestAPreviewRefusesAGuardThatLeavesABlockOut$` | Pass |
| First commit, on et-seams with only `first-commit.patch` | `^TestAnEditParsesTheSameMarkdownOnce$` | Fail on whole-document parse counts, with `the edit parsed a whole document ... times to compare it, want ...`; build/setup/quote failures do not prove red |
| Control 4, sharing disabled | `^TestAnEditParsesTheSameMarkdownOnce$` | Fail on extra whole-document parses |
| Control 6, guard refuses immediately | `^TestOneRunCoversAGuardAsTwoRunsDo$` | Fail with a seed mismatch showing changed refusal precedence |
| Control 7, operations replayed for coverage | `^TestAnEditParsesTheSameMarkdownOnce$` | Fail on extra whole-document parses in guarded list cases |
| Control 8, preview omits its guard | `^TestAPreviewRefusesAGuardThatLeavesABlockOut$` | Fail because preview returns nil under the incomplete guard |

All remain pending. No test, build, vet, lint, formatter, Go interpreter/compiler, CI status read, or runtime behavior invocation was run in this pod. The parent owns those checks, including formatting and Gazelle if required by integration.

## Source-only preparation checks actually run

Final command:

```sh
python3 /legion/scratch/tmp/et/report/adds-repair/prepare.py && python3 /legion/scratch/tmp/et/report/adds-repair/check_patches.py /legion/scratch/tmp/et/report/adds-repair/patch-check.Gau3Y6
```

Final output, exit 0:

```
Prepared repair.patch, first-commit.patch, files/, controls/, and source pins.
first-commit.patch applies to et-seams with only the counter test added.
repair.patch applies to the pinned et-adds production commit.
4-nothing-is-shared.patch applies after the repair.
6-the-guard-refuses-at-once.patch applies after the repair.
7-the-guard-runs-the-operations-again.patch applies after the repair.
8-a-preview-without-its-guard.patch applies after the repair.
```

The private index directory was made with `mktemp -d`, then deleted by its exact path after the check. To repeat, create a new directory with `mktemp -d /legion/scratch/tmp/et/report/adds-repair/patch-check.XXXXXX` and give its returned path to `check_patches.py`. This proves patch applicability only; it proves no Go behavior.

An earlier preparation attempt caught a missing `new file mode 100644` header in the generated tests-first patch (`error: dev/null: does not exist in index`). `prepare.py` now emits that header, and the final run above accepted every patch.

## Reuse, review, propagation, and limits

Checked the CodeGraph warm lease before code lookup; no active lease and no workspace `.codegraph` index were present. No index was built. Used narrow reads/grep of the assigned files and existing helpers. Reused `blockIDOfText`, `newTestService`, `joinedApplyOps`, `CountReadBacksForTest`, `guardCoverage.collect`, `requirePreconditionCoverage`, and the frozen two-run oracle; added no production seam or test helper.

The completed change is mechanical fixture text substitution. A self-review compared the generated patch with the original test and retained all assertions. There is no source simplification to make. The new proof scripts were reviewed in source; they have not been linted or executed as a proof runner because all such checks belong remotely. No fresh reviewer or worker was spawned; the assignment permits one worker.

`ws/row-docs/packages/envoy/internal/dispatch/docs/edit_read_backs_hooks_test.go` still contains the same ambiguous fixture (constant at line 19; row anchor at line 30; block lookup at line 31). The parent must propagate this fixture substitution there, preserving that branch's existing imports and other edits. This worker read that file only. No production fix path is currently ready to propagate; the full frozen-oracle output must decide that.

Departures and unfinished work: functional verification and the guard root cause remain with the parent under its latest instruction. The final report is delivered now rather than waiting solely for the queued oracle result. The previous production changes and passing pmdoc/API evidence are preserved. No timing trial or whole-package run was added to this focused repair.
