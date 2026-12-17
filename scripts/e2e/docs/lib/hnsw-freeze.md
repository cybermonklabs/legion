# lib/hnsw-freeze.sh

`hnsw-freeze-scenarios.sh`, `hnsw-freeze-all.sh` and `hnsw-freeze-seed.sh` execute this shared build route with their mode (`scenarios`, `freeze-all` or `seed`) as its first argument.
It requires `--base-commit` with a full 40-hex main commit, `--output` with an absolute evidence directory, `DATABASE_URL` and disk-backed `TMPDIR`.
Before creating directories or building, the helper clears `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE` and reads `DATABASE_URL` by name through the existing libpq loopback guard.
The guard accepts only `127.0.0.1`, `localhost` or `::1`, requires libpq, and refuses other inputs with one safe diagnostic line and exit 2.
The output directory must be empty, so a new run cannot reuse an earlier successful verdict; the builds runner may create the empty directory before starting the command.
It builds only in the builds Job that invoked it; there is no local or issue-pod build route.

The scratch server must be PostgreSQL 18 with the pgvector and pg_textsearch extension files installed.
Start that server with `pg_textsearch` in `shared_preload_libraries`.
Set `pg_textsearch.compress_segments=off` in that scratch server's startup command for pg_textsearch 1.5.1.
The login must be able to create databases and any required extensions not inherited from their template.
On plain PostgreSQL, creating `pg_textsearch` requires a superuser; an installed extension inherited from the template needs no extension-creation privilege.
These are scratch-server prerequisites; do not change production flags or restart a production server for the proof.

The helper builds `cmd/dispatch` and `cmd/dispatch-freeze-test` from the checkout and records the checkout commit and each binary's SHA-256.
Scenario and freeze-all modes use `dispatch-freeze-test --mode mutants` to write checked source overlays outside the checkout, then build their own wrong server binaries: scenario mode its seven, freeze-all mode its four.
Seed mode archives the recorded main commit into its own scratch directory and builds that server, then builds the checkout's unmodified `cmd/dispatch-seed`.
Only seed mode stamps its two server builds with production's `-ldflags "-X main.buildCommit=<full-source-SHA>"` syntax.
The head stamp is the recorded `git rev-parse HEAD` value, shared by the exact same warm, high-control and low binary.
The distinct main binary carries the validated `--base-commit` value.
Scenario and wrong-build overlay arguments remain unchanged, and the seed generator remains unmodified.
Builds are serial and each uses `-p 2`.
Go's cache, module cache and temporary files stay under its private `TMPDIR` directory.
Each build, baseline fetch/archive, proof driver and cleanup operation prints labelled begin/end lines with elapsed seconds and status.
The helper copies stdout and stderr to the retained Job output and each stage's log, including the existing build logs, `head.log`, control logs and outer `seed.log`.
The output copy stays alive during an INT or TERM sent to the process group so the driver's shutdown output can drain; the proof processes still receive the signal.
`stages/<label>.txt` holds each shell stage's closed end record.
EXIT cleanup explicitly binds `GOMODCACHE` to that directory's `go-mod` child and runs `go clean -modcache` before removing the exact mktemp directory.
Go removes its read-only module-cache directories; cleanup never clears an inherited or shared cache, even when setup failed before exporting the private cache settings.
The helper uses [`lib/run-verdict.sh`](run-verdict.md) and calls `run_end` only after the final verdict checkpoint.
A zero exit status before that completion mark is a failure.
It prints `PASS` once only if proof work, the final checkpoint and both cleanup operations succeed without a signal.
INT and TERM outside EXIT cleanup retain their signal termination status.
During EXIT cleanup, handlers record INT as 130 and TERM as 143 while still attempting both cleanup operations.
An original proof failure keeps its status ahead of cleanup signals, cleanup command failures and evidence errors.
Without a proof failure, cleanup signals take precedence over cleanup command failures, which take precedence over capture/checkpoint failures.
The failure verdict is `FAIL cf-<mode>; evidence: <dir>` on stderr.
Evidence under `--output` is retained on success and failure.

When the runner supplies `RT_STORE`, the helper checkpoints source identities, closed binary-hash snapshots, stage records and the produced top-level verdict with visible `"$RT_STORE" put <file> <name>` calls.
The driver also checkpoints server settings, database names, completed record JSON and per-case verdicts as they close.
`server.json` includes `shared_preload_libraries` and `pg_textsearch.compress_segments` alongside the existing server settings.
Driver checkpoints share the existing proof deadline and signal cancellation, including final record and verdict stores.
Cancellation kills only the store helper's owned process group, including its upload subprocess; it starts no new timeout or grace period.
Produced verdicts are written locally and printed before their final checkpoint attempt; an expired or cancelled context prevents that attempt from starting an upload.
Completion probes still print at their existing cadence; their last sample is checkpointed when the next existing wait, record or case return closes that fill stage, not on every probe.
The seed child's log is checkpointed only after it closes, retaining its row-count report.
No growing log, binary or database is uploaded by these checkpoints.
Names under `cf-scenarios/`, `cf-freeze-all/` or `cf-seed/` mirror the wrapper's evidence paths.
A direct driver invocation also includes its output directory's basename, which must use the store's safe name characters: letters, digits, `.`, `_` and `-`, and must not be `.` or `..`.
Without `RT_STORE`, the same local evidence and streamed output remain available; neither helper discovers or installs a storage tool.

A failing command keeps its exit status even when capture or checkpointing also fails.
If the command succeeds, a capture, closed-stage write or checkpoint failure still makes the wrapper exit nonzero.
Expected wrong-build failures are checked separately from capture/store failures: their driver runs without `RT_STORE`, and the wrapper checkpoints their closed JSON before accepting their exact behavioral verdict.
Go-side child, close and checkpoint errors keep that order, reporting secondary errors without replacing an existing proof failure.
JSON evidence keeps its existing shape, indented bytes, final newline and permissions.

`dispatch-freeze-test` constructs the complete environment of each server instead of inheriting Dispatch, Envoy, NATS or cloud credentials.
It adopts sockets through the existing `lib/held-port.py` helper, waits for the actual listening log and `/healthz`, and stops only its own processes.
It creates isolated databases using `strategy file_copy` and `testdb.WithoutJIT` and records each database name without its connection string.
For scenarios, it runs `Migrate` followed by `BuildSearchIndexes` on the empty database before the harness creates any controlled fixture, lock or snapshot.
Seed mode leaves search-index initialization to the unmodified seeder's normal migration and `BuildSearchIndexes` startup before its corpus is written.
The driver prints database setup, the seed child, each labelled server's readiness and stop, existing waits and every supplied harness record.
Readiness progress distinguishes discovery of the held port, the actual listening log and successful HTTP readiness without logging connection strings, child environments or full command arguments.
Every completion-probe map and measurement/control record prints with its existing label from the same serialization used for its JSON file.
The server login and PostgreSQL URL belong in environment inputs, never in a Job manifest or its arguments.
The Go command independently validates every pgx-parsed and fallback host with `routes.LoopbackName`, without resolving names or accepting IPv4-mapped IPv6 addresses or zones.
The shell helper's stricter libpq policy still requires exactly `127.0.0.1`, `localhost` or `::1` for proof runs.

For direct diagnosis after the binaries have been built:

```bash
DATABASE_URL="$DISPATCH_TEST_DATABASE_URL" /work/freeze-scenarios/bin/freeze-test \
  --mode scenarios --case e --binary /work/freeze-scenarios/bin/dispatch-head \
  --root "$PWD" --output /work/freeze-case-e
```

The command's `--timeout` bounds the whole drive, not the product's VACUUM statement.
The direct CLI default is four hours; the shared helper's seed invocation alone passes `--timeout 7h`.
See the [seed guide](../hnsw-freeze-seed.md) for the enclosing Job and timeout recipe.
Scenario lock waits use the product's real 30 seconds.
Before each seed measurement or control, the driver passively observes persisted fill and queue markers, catalog search-index readiness, and each project's meaning-vector partition and graph.
It also observes this build's document block-index debt, whole/block grammar and item block-index debt, pending document settlements and embedding-window debt.
It reuses the document block-index consumer's SQL and the window consumers' APIs, including their retired-document and marking-rule semantics.
It reads grammar queues, item block-index markers and pending settlements directly in one SQL snapshot.
The `search_indexes` probe calls `SearchIndexesReady`; it issues no HTTP search that could drain queues.
Each Warm tick first reads the real `/healthz` response once for its nullable commit and decisions counter.
It resolves the unique live `processes.Live` row matching that commit once and returns the actual instance ID, commit and registry `StartedAt` without another health request.
Missing or ambiguous identity, or a missing registry start, is an error.
Registry `StartedAt` is not the facts loop's private `schedule.started`; the database and process clocks can differ, and no universal registration/start ordering is assumed.
Warm also captures the first complete actual `dispatch: Legion facts pass started` line from this process's own `Process.Logs` once, using the existing complete-row and text-field log helpers.
It parses that line's `started` field, not its header `time`, and adds one millisecond to round outward from the real text handler's millisecond truncation.
It retains the raw field as `facts_pass_started_raw` and the result as `facts_loop_start_upper_bound`, then never calls `Logs` again during that Warm invocation.
The pass line follows capture of the private start, so this is a conservative upper bound, not an exact private timestamp.
While the first complete line is absent, Warm records `facts_loop_start_missing` and not-quiet evidence, with no facts snapshot, and continues polling all the other completion predicates.
Malformed first-pass evidence errors; no registry-time, zero or observation-now fallback is allowed.
Once evidence is available, `legion_facts_quiet` and `legion_facts_owed` use the facts consumer's helpers in one repeatable-read, read-only snapshot.
Each bounded tick records structured `legion_facts`: registry identity/start, raw first-pass field and bound, observation time, project marks and standing, and the named debt list.
Each project mark records its build, time and row count, or null when no mark exists.
Standing records both `whole` and `yielded`, evaluated with the observed health commit and loop-start upper bound in the consumer's strict `computed_at < start` comparison.
The bound can add potential whole debt but cannot erase it.
Whole standing under this bound is not evidence that a whole computation occurred.
A foreign mark inside the uncertainty window may remain not quiet even when the actual loop yields; the proof fails closed rather than bypassing the debt or claiming a recomputation.
Empty project maps and debt lists are recorded too.
A project is in that observation when it has a Legion setting, a recorded observation or a stored facts row, the consumer's own membership rule.
With no such project, the server needs no stamp, but still needs its registry identity and first-pass bound; with a project, a server whose health commit is null or empty is an error.
The observer requires recorded cursors, no lost delivery cursor, no whole-project standing and no unrecorded stamped-build roll.
It allows the consumer's legitimate yielded standing, a mark another build wrote after the loop-start bound, without requiring current-build ownership.
The unmodified seed's `dispatch-seed` mark is dated before any server starts, so that project stays whole debt until the consumer computes it.
Applicable other-build rows, filings and workflow plan/run comparisons must still owe nothing.
The cursors must cover committed events, observations through their head rather than only ahead, and the delivery change head.
The delivery outbox must be empty.
After the high control stops gracefully and its unchanged-frozen-XID control passes, the driver takes a new passive facts snapshot with the retained registry identity, health commit, raw first-pass field and loop-start upper bound.
It neither resolves the stopped server's identity again nor substitutes a new registry-time or fence-time bound.
The structured `seed-pre-low-facts` record must have empty debt before the low process starts, or `seed_pre_low_facts` fails without waiting.
The low process still runs every Warm probe after restart.
These observations write no marker, start no consumer and drain no work.
The facts snapshot describes committed state at its read, not a guarantee against later writers.
Empty debt does not establish that the observed build recomputed the project whole.
The proof uses the seeder at its measured head and records its actual standing rather than forcing a yield or a whole read.
Live Warm regression fixtures use the actual process's `Output.String` log callback.
Stopped-consumer health-handler fixtures use explicitly labelled canonical first-pass evidence from a real `slog.TextHandler`, not a hand-typed timestamp or a claim that those handlers run the consumer.
The observation cadence is one second; the [seed guide](../hnsw-freeze-seed.md) lists the complete barrier.
A failed behavior is distinguished from a failed prerequisite in each `verdict.json`, so shell controls cannot accept an unrelated nonzero exit.
An unfinished stage's begin line and latest labelled records identify where execution stopped; a silent interval alone is not evidence that seeding or VACUUM is slow.

## Wrong-build overlays

The proof command's `mutants` mode writes eleven explicit wrong versions of `hnswfreeze/freeze.go` or `hnswfreeze/population.go`, each with its Go overlay map: `cf-scenarios`' seven and `cf-freeze-all`'s four.
It requires only `--root` and `--output`: it needs no database, `DATABASE_URL` or `--binary`.

```bash
/work/freeze-scenarios/bin/freeze-test \
  --mode mutants --root "$PWD" --output /work/freeze-mutants
```

The command reads the sources under `--root` and never edits that checkout.
Every substitution site and catalog-read boundary must match exactly once; a missing or repeated site stops generation rather than leaving a wrong build equivalent to head.
The output parent may exist, but each named per-mutant directory must be new; an existing one is refused.
`identities.json` records each original source's SHA-256 and, for each wrong build, the file it replaces, its SHA-256 and its overlay's absolute path.
Each overlay has absolute source and replacement paths in its `Replace` map.

These seven are `cf-scenarios`' wrong builds of `freeze.go`:

- `index-cleanup-on` changes only the VACUUM's `INDEX_CLEANUP OFF` to `ON`; case a must reject the reported index scan.

- `no-freeze` drops `FREEZE` from the VACUUM; case a must reject a catalog `relfrozenxid` that stays short of the removable cutoff, in a run with no checkpoint between the tables' creation and the pass.

- `no-lock-timeout` sets that statement's lock timeout to zero; case d must reject a wait beyond 30 seconds.

- `cached-catalog` keeps the first catalog query, scan and error handling together inside a first-read branch, then reuses that inventory, ages included; case b must reject it on `stale_inventory`, a second run of the first heap before the database is aged again.

- `known-tables-only` reads the catalog once in the same way, then reads only the current ages of the heaps that first read found; it never vacuums a heap frozen meanwhile, so case b must reject it on `rediscovery`, the missing run for the heap created after the first pass.

- `server-limit` removes the 50000000 margin from the production threshold expression; case a must reject the absence of an owed vacuum.

- `omitted-cutoff` removes the completed log's cutoff and cutoff-age fields; case e must reject their absence.

These four are `cf-freeze-all`'s:

- `hnsw-only` reads the catalog over the relations with an HNSW index alone; case a must reject `pg_catalog.pg_type` left unfrozen (`pg_type_frozen`).

- `main-age-only` judges each relation by `age(c.relfrozenxid)` alone, not the older of its own and its TOAST table's age; case b must reject the table whose TOAST table alone is past the threshold left unfrozen (`toast_age`).

- `shared-catalogs` drops `not c.relisshared` from `population.go`'s `FreezePopulation`; case a must reject a shared catalog's run line or moved `relfrozenxid` (`shared_catalog`).

- `oldest-before` moves the pass's read of the oldest relation from after its table loop to before it, one statement whose two sites are each checked; case c must reject the line that a read of `pg_class` after the pass contradicts (`oldest_after_vacuum`).

The shell helper compiles these actual wrong sources and runs their assigned cases; no production switch pretends that work was done incorrectly.
Each control preserves the full server log and must fail its specific behavioral predicate.
