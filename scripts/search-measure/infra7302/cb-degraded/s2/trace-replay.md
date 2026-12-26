# Shared trace replay

`testdata/infra7302_trace_test.go` records each pgx query or batch event with its original SQL, arguments and error.
Replay reads PostgreSQL scanner tokens from the existing `github.com/wasilibs/go-pgquery` dependency.
A semicolon token ends a statement; semicolons in strings, dollar quotes, quoted identifiers and comments do not.
Comments remain in replay SQL but do not classify a transaction boundary, setting or savepoint command.

Replay reads backwards on the target connection, stops at the most recent successful transaction boundary, then applies the selected statements in their original order.
The JSON `settings` field contains this replayed prelude: successful settings, `SAVEPOINT`, `ROLLBACK TO` and `RELEASE`.
PostgreSQL executes that prelude in the existing replay transaction, so rollback restores settings and PostgreSQL resolves nested scopes, duplicate names and releases.
An unknown savepoint scope returns a replay error before EXPLAIN or target execution.
Replay includes settings after `BEGIN` and snapshot import in a combined opening event.
It sends neither transaction starts and ends nor snapshot import to the replay transaction.
Failed single-statement events contribute no prelude statement.
Separate successful settings, a failed queue query, and successful rollback and release events remain replayable.
A failed event containing multiple statements is refused because its error does not identify which preceding statements completed.

An unsplit selected statement retains its original SQL and argument list, including pgx options and query rewriters.
For a split event, replay copies metadata without changing the recorded event, retains pgx execution options, and projects positional arguments onto each selected statement.
Repeated references share one projected argument; only parameter tokens are renumbered.
A split event with a query rewriter is refused because a rewriter can depend on the full original SQL or connection.
No shared trace caller sends a query rewriter in a combined setting event.
An unreadable successful event returns a replay error rather than omitting unknown settings.
An unreadable failed event is excluded; scanner panics remain fail-closed.
The replay still lifts only `statement_timeout` before EXPLAIN.
The captured per-item timeout must not cut short EXPLAIN ANALYZE; no plan reads that setting.

## Narrow behavioral proof

`testdata/infra7302_trace_replay_test.go` contains two parser-only roots and one small PostgreSQL root.
The parser roots drive the query and batch tracer callbacks, then inspect the prelude or the error returned by `explain`.
They cover combined opening, standalone and multi-statement order, overrides, quoted semicolons, comments, failed single-statement exclusion, ambiguous combined-event refusal, connection isolation, transaction boundaries, source-event preservation, and argument projection.

`TestInfra7302TraceReplayPostgres` needs only `LEGION_TEST_PG_DSN`, naming an isolated test database.
It creates no table, schema, migration or search fixture.
It exports and imports a real snapshot, traces a combined opening and later settings, records one invalid setting under a savepoint, and closes both source transactions.
It also traces the pass timeout-setting SQL, successful batched settings, a separate unrelated SQL error, and separate rollback and release statements.
The source target must read the restored settings before replay compares its rows with the same literal values.
The proof calls `infra7302Trace.explain` on a separate pool and requires an EXPLAIN plan and matching rows.
Subtests cover nested scopes, outer rollback, released scopes, duplicate names and repeated rollback.
Unknown or discarded scopes and ambiguous failed combined histories must return errors with no plan or rows.
The original snapshot has ended before replay, so replaying the snapshot import would fail.
The replay pool starts with `enable_seqscan=on`; only the combined opening sets it off.
The assertion therefore detects the opening-setting omission without an index, row-bound or plan-shape assertion.

`controls/trace-opening-settings-omitted.patch` changes only traversal of a boundary-prefixed event.
It ignores that event's trailing settings while retaining the scanner, savepoint replay, statement argument handling and all proof assertions.
The PostgreSQL root must then fail at `replayed current_setting values`, with `enable_seqscan` reported as `on` instead of `off`.
This control isolates the opening omission without changing the other replay behavior.
Apply it only to the disposable placement; restore the exact saved bytes and compare them afterwards.

The proof requires an isolated `LEGION_TEST_PG_DSN` and exact copies of the shared trace and its proof file from `testdata/` in a disposable package under `packages/envoy`, so Go's internal imports remain valid without compiling the API package or running its `TestMain`.
Record the source and copied hashes, then run the selected roots from the disposable package:

```sh
go test -count=1 -p=1 -v -timeout=60s -run '^TestInfra7302Trace(SettingsBefore|SettingsUnreadable|ReplayPostgres)$' .
```

Apply the opening-omission control only to the disposable trace and run `TestInfra7302TraceReplayPostgres` alone.
Require its specific `replayed current_setting values` failure, restore and compare the exact bytes, and rerun the selected roots.
Keep both streams and each raw exit; a compilation or provisioning error is not a caught control.

Measurement consumers copy the shared trace file, not the optional proof file.

This proof establishes replay fidelity only.
It establishes no S2 access path, work bound or full-grid result.
All original grid cases, assertions, item markers, analyzer rules, fixture values, project-removal controls and retained failure artifacts remain unchanged.
