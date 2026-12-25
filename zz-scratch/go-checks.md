# Go review checks

Run the checks after integration in a builds Job through `$LEGION_REMOTE_TEST`.
Do not run Go, Postgres, or browser checks in the shared issue pod.
Use the integrated revision, not candidate `390e46037897eb7ee47e7c58d6bfed439caa4a1b` alone.

## Named Go checks

Run from `packages/envoy` with the Job's isolated `LEGION_TEST_PG_DSN` exported as `DISPATCH_TEST_DATABASE_URL`.
Never use `OMP_SESSION_SQL_DSN_FILE`.

```bash
go test -count=1 -timeout=3m -v -run '^TestAPassWaitsOnlyForTheFirstIssueItLeaves$' ./internal/dispatch/refs
go test -count=1 -timeout=3m -v -run '^TestTheMarkLoopCountsAFreshMarkOnceItHasWaited$' ./internal/dispatch/refs
go test -count=1 -timeout=3m -v -run '^TestTwoMarksInsideTheMarkDelayMakeOneCount$' ./internal/dispatch/refs
go test -count=1 -timeout=3m -v -run '^TestEveryRestoreScriptMarksEveryIssue$' ./internal/dispatch/refs
go test -count=1 -timeout=3m -v -run '^TestEveryRestoreScriptRunsOnASchemaWithoutTheMark$' ./internal/dispatch/refs
go test -count=1 -timeout=3m -v -run '^TestTheCorpusCopyEndsByMarkingEveryIssue$' ./internal/dispatch/refs
go test -count=1 -timeout=3m -v -run '^TestEveryCountedWriteLeavesItsMark$/^issue_links$/^a_link_to_an_issue_beside_another$' ./internal/dispatch/refs
go test -count=1 -timeout=5m -v -run '^TestTheWorkerKeepsQOf(Artifacts|AskBlockRefs|AskBlocks|BlockRefs|CommentBlockRefs|CommentBlocks|DocumentBlocks|GraphNodes|GraphTuples|IssueLinks|Issues|MessageBlockRefs|MessageBlocks|Refs|OtherWrites)$' ./internal/dispatch/refs
```

The last command exercises the unchanged relation behavior tests after deleting their source-inventory test.
No existing relation test was removed.

Repeat the two changed loop cases with the race detector:

```bash
go test -race -count=1 -timeout=3m -v -run '^(TestAPassWaitsOnlyForTheFirstIssueItLeaves|TestTheMarkLoopCountsAFreshMarkOnceItHasWaited)$' ./internal/dispatch/refs
```

The loop timer spans are virtual 125 ms and 250 ms.
They do not add a real 30 s or 60 s wait.
Each case still performs real PostgreSQL work.
The worker did not measure their final wall time.

## Negative controls

`go-controls.py` runs four baseline tests, eight independent mutations, then the four restored baselines.
Run it from the integrated repository root inside the builds Job:

```bash
python3 "$RT_INPUTS/go-controls.py"
```

The script needs `LEGION_TEST_PG_DSN` and sets `DISPATCH_TEST_DATABASE_URL` from it.
It runs each named check with `go test -count=1 -timeout=3m -v -run '^TestName$' ./internal/dispatch/refs`.
It restores each mutated file byte-for-byte in `finally`, before the next mutation.
It fails unless each mutation causes the specified assertion or SQL syntax failure.
It prints every command, its output, and its exit code.
Do not apply these mutations to the deliverable working copy.

| Control | Expected rejection |
| --- | --- |
| Replace `time.After(pass.Ripe)` with `time.After(backlinkMarkDelay)` | At virtual 125 ms, ACME-2 still owes a mark, but only ACME-5 should remain. |
| Disable the young-mark branch | A fresh ACME-4 mark is already counted at virtual time zero. |
| Replace the ripe timer with `nil` | ACME-4 still owes its mark after virtual 250 ms. |
| Unescape both `$$` delimiters in `loadtest/cluster/cluster.sh` | PostgreSQL rejects the shell-expanded SQL. |
| Unescape both `$$` delimiters in `loadtest/replay.sh` | PostgreSQL rejects the shell-expanded SQL. |
| Unescape both `$$` delimiters in `scripts/dev-postgres.sh` | PostgreSQL rejects the shell-expanded SQL. |
| Unquote corpus-copy's `<<'SQL'` delimiter | PostgreSQL rejects the PID-expanded heredoc SQL. |
| Break AWS restore's DO literal with an unescaped `$$` | PostgreSQL rejects the shell-expanded SQL. |

The AWS source uses a single-quoted SQL body inside a shell double-quoted argument.
It has no escaped dollar delimiters to remove.
The AWS control breaks that actual form rather than inventing an escaped form it does not use.
The baseline and restored checks also exercise all five restore sources against an older schema without the marking function.

For transport, upload `go-controls.py` as a generation-pinned input using the parent's existing staging procedure.
The remote runner accepts `--input 'go-controls.py=<object>#<generation>@<sha256>'` and exposes it under `$RT_INPUTS`.
An invocation after staging is:

```bash
"$LEGION_REMOTE_TEST" --project infra --owner engineering --ref "$INTEGRATED_SHA" \
  --input "$GO_CONTROLS_INPUT_PIN" \
  --out /legion/scratch/tmp/i7290/review-fixes/go-controls.log \
  --sh 'python3 "$RT_INPUTS/go-controls.py"'
```

`GO_CONTROLS_INPUT_PIN` is the complete `go-controls.py=<object>#<generation>@<sha256>` value.
The parent supplies it from the upload result.
No Job was launched by this worker.

## Repository checks for the parent

From the repository root:

```bash
gofmt -l packages/envoy/internal/dispatch/refs/backlink_worker_test.go packages/envoy/internal/dispatch/refs/backlink_repair_test.go packages/envoy/internal/dispatch/refs/backlink_marks_test.go
bazel run //:gazelle
bazel test --config=ci --nocache_test_results //:gazelle_test //packages/envoy/internal/dispatch/refs:go_sleep_test
```

The new imports are standard-library packages only.
Existing test sources already use `clocktest`, so no non-standard dependency was added.
The parent owns any generated BUILD changes.
No fixed-source-wording or documentation-count test was added.
