# Go review fixes

The working copy contains test and documentation changes only.
No product Go file or product script was changed.
Go checks and mutation runs remain for the parent in a builds Job.
No passing Go result or successful mutation rejection is claimed here.

Workspace: `/legion/scratch/tmp/ws-review-fixes`.
Starting candidate: `390e46037897eb7ee47e7c58d6bfed439caa4a1b`.

## Findings

### 1. Shell interpretation of restore SQL: confirmed by source

The old `restoreScript.statement` returned the captured literal after replacing `\$` with `$`.
It did not interpret shell expansion.
Unescaped `$$` therefore reached PostgreSQL unchanged in the test, although a shell would replace it with its PID.

The four double-quoted sources are:

- `packages/envoy/loadtest/cluster/cluster.sh:3229`.
- `packages/envoy/loadtest/replay.sh:339`.
- `packages/envoy/scripts/dev-postgres.sh:90`.
- `packages/envoy/infra/aws/dispatch_scripts.go:31`.

The first three use escaped dollar delimiters.
AWS uses a single-quoted SQL body inside its double-quoted shell argument.

`backlink_repair_test.go:400` now passes the script's complete quoted argument to Bash's builtin `printf`.
Bash runs with no startup files, an empty working directory, no inherited environment, and a PATH without external commands.
Only the extracted SQL argument is evaluated, not the restore script.
`exec.CommandContext` resolves Bash before applying the child's restricted environment.
The existing tests then execute the interpreted SQL against PostgreSQL and assert the restore mark and repaired counts.

Corpus-copy's regex now captures the actual heredoc introducer, body, and terminator.
A builtin read/printf loop reads that heredoc under its original quoting.
Its `<<'SQL'` form therefore retains literal `$$`.
The reader also accepts an unquoted introducer, so removing its quotes reaches PostgreSQL as expanded SQL instead of failing a source-wording match.

Both existing restore tests retain all five sources and the no-mark control.
Runtime confirmation remains pending.
The prepared runner removes escaping independently from all three escaped sources, breaks AWS's actual SQL form, and unquotes corpus-copy's heredoc.

### 2. Returned wait did not prove the loop used it: confirmed by source

At the candidate, `TestAPassWaitsOnlyForTheFirstIssueItLeaves` called `worker.Pass` and checked `pass.Ripe` only.
The loop's `time.After(pass.Ripe)` call is in `backlink_worker.go:315`.
Changing that argument could not affect the candidate test.

The test retains the pass-level checks with a fixed database-time input.
It also runs the real `RunBacklinkMarks` loop against real PostgreSQL.
Its ACME-2 mark has waited 125 ms and its ACME-5 mark has waited none.
At virtual 124 ms both remain owed.
At virtual 125 ms only ACME-5 remains.
At virtual 250 ms neither remains, and the stored counts equal the live counts.

The test uses `synctest`, already used by the neighboring textversions package.
A test-only `BacklinkPool` wrapper replaces only the owed-issues SELECT's current-time expression with a parameter.
All mark distribution, mark taking, issue selection, claims, counts, commits, and timer scheduling remain real code.
No product hook was added.
The shared helper creates the loop's selectable wake channels inside the bubble and joins the loop on cancellation.

The prepared `time.After(backlinkMarkDelay)` mutation must fail at virtual 125 ms.
It was not executed here.

### 3. Fresh-mark test could pass after a delayed wake: confirmed by source

The candidate sent the wake after several database calls, then compared `counted_at` with the original mark time.
If those calls or scheduling consumed 250 ms, immediate counting could satisfy its lower bound.

The test now starts the loop at rest inside the same virtual-clock helper.
After the real write, it anchors the SELECT's current time to the actual mark timestamp.
No wall-clock setup deadline is asserted.
The test observes ACME-4's pending mark and stale stored count at virtual zero and 249 ms.
At virtual 250 ms, with no extra wake or probe tick, it requires no pending mark and correct stored counts.
Both loop tests run in parallel.

The no-delay and missing-timer mutations are prepared in `go-controls.py`.
They were not executed here.

### 4. Serial guidance was stale: confirmed by source inspection

The candidate listed the already-parallel `TestAPassWaitsOnlyForTheFirstIssueItLeaves` as serial.
It also omitted existing serial cases in `backlink_wakes_test.go`, `backlink_statement_bound_test.go`, and `lock_waits_test.go`.

The updated guide lists 18 serial top-level tests:

- Seven non-backlink cases: the xid-window test, two measurements, three logger replacements, and the registry mutation.
- Three role-default lock-wait tests.
- Eight backlink cases: three process-wide holds, four loop/mark wall-clock checks, and one role-default fill-gate check.

The guide explains why PostgreSQL's current-time value needs a test substitution in the virtual-clock cases.
No fixed-wording or fixed-count source test was added.

A read-only Python source inventory printed all 18 cases and found each had a `nolint:paralleltest` directive.
Its output was:

```text
Total serial tests in refs: 18
  backlink_fill_test.go: TestHeldIssuesAreNotCountedUntilReleased (nolint=True)
  backlink_statement_bound_test.go: TestTheFillsAloneCountWaitsAtItsGateUnderTheCountsBound (nolint=True)
  backlink_wakes_test.go: TestTheMarkLoopProbeWakesItForAnOverdueMarkAlone (nolint=True)
  backlink_wakes_test.go: TestTheFillIsWokenByACountsCommitAndAfterItsEndByRegistrationAlone (nolint=True)
  backlink_wakes_test.go: TestAFillIsWokenByAChangeOfMembershipAfterAClaimItSkippedEndsWithNoNotice (nolint=True)
  backlink_wakes_test.go: TestReleasingTheIssueHoldWakesTheFillAndTheMarkLoop (nolint=True)
  backlink_worker_test.go: TestANewDefinitionWakesTheMarkLoopAndTheFill (nolint=True)
  backlink_worker_test.go: TestAWriteTheFillHoldsIsCountedOnceItsRoundEnds (nolint=True)
  excerpt_statement_plans_test.go: TestExcerptStatementPlans (nolint=True)
  grammar_reindex_xid_window_test.go: TestTheGrammarReindexTakesItsTransactionIdOnlyAtItsWritePhase (nolint=True)
  lock_waits_test.go: TestTheIndexsStateLockWaitsPastTheRolesDefault (nolint=True)
  lock_waits_test.go: TestTheExcerptsOweLockWaitsPastTheRolesDefault (nolint=True)
  lock_waits_test.go: TestTheBacklinkCountsLocksWaitPastTheRolesDefault (nolint=True)
  resolver_test.go: TestAFailedResolverLeavesTheWriteStoringTheTextAsWritten (nolint=True)
  resolver_test.go: TestAFailedPrefixReadQuotesNothingAReferenceWrote (nolint=True)
  resolver_test.go: TestAnAmbiguousShortIDReadsAsWrittenAndLogsNothing (nolint=True)
  statement_timing_test.go: TestStatementTimings (nolint=True)
  visibility_comparison_test.go: TestAKindComparesTheAuthorOrTheCredentialItsEntryStates (nolint=True)
```

### 5. mixedCases prose disagreed with issue_links: confirmed by source

The `issue_links` fixture expects both source nodes on insert and update.
The old general comment claimed only the non-counted link's source was marked.
The false/restating comment was deleted.
The fixture SQL and expected marks remain unchanged.

### Parent's additional inventory cleanup

Removed `TestTheWorkerKeepsQOfEveryMarkedRelation`, `workerKeepsQOfTest`, and their now-unused `os` and `regexp` imports.
The regex and test were referenced only by that source-inventory block.
All 14 split relation tests and `TestTheWorkerKeepsQOfOtherWrites` remain unchanged.
No mark/count behavior case was deleted.
The named-check list includes those behavior tests.

## Files changed

- `packages/envoy/internal/dispatch/refs/backlink_worker_test.go`: shared virtual-clock database adapter, deterministic loop-delay assertions, preserved direct-pass assertions, and removed source-inventory test.
- `packages/envoy/internal/dispatch/refs/backlink_repair_test.go`: actual shell interpretation of all restore SQL, including distinct heredoc semantics.
- `packages/envoy/internal/dispatch/refs/backlink_marks_test.go`: deleted false/restating `mixedCases` prose only.
- `docs/testing/a-test-in-dispatchs-smaller-packages-runs-beside-the-others.md`: current serial inventory and virtual-clock constraint.

No new top-level test was added.
The changed timer checks advance 125 ms and 250 ms virtually.
No real 30 s or 60 s wait was introduced.
Final wall-clock durations have not been measured.

## Checks and deliberate controls

Exact named Go commands, the race command, Gazelle/format/sleep-lint commands, remote invocation, and expected mutation failures are in `go-checks.md` beside this report.
`go-controls.py` is the executable remote runner.
It runs four baseline checks, eight independent mutations, and the four restored baseline checks.
It restores every mutated file in `finally`.
It rejects a mutation result unless the output contains the expected behavior failure or PostgreSQL syntax error.

No Go build, Go test, Postgres run, browser run, lint, formatter, Gazelle, or CI run was executed.
Therefore there is no Go-check output to paste.
CodeGraph was unavailable because this workspace has no index, so source reads and searches supplied the evidence.

Two local actions departed from the no-check request:

1. `python3 -m py_compile /legion/scratch/tmp/i7290/review-fixes/go-controls.py` returned exit 0 before unused-import cleanup. This checked only the scratch runner's Python syntax, not Go behavior.
2. A shell-only probe of restore interpretation stopped at its first child launch with `env: ‘bash’: No such file or directory` and exit 127. The probe used `env -i PATH=/nonexistent ... bash`, unlike the Go helper's pre-resolved `exec.CommandContext`. It reached neither SQL interpretation nor PostgreSQL and supplied no behavior evidence. It was not rerun.

No production file was changed by either action.
The parent must run the integrated baselines and deliberate controls before claiming the mutations are caught.
