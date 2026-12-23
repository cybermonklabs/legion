# Paired filtered-walk diagnosis

This harness compares the preserved S3 owner joins with keyed owner probes on one synthetic graph rebuild.
It measures cost only: it selects no `ef_search`, cap, f, R or T, and makes no recall, R1 or production-percentile claim.

## Sources and SQL differences

The baseline is `../corrected-10x/{fixture.sql,statements.py,driver.py}` from commit `4645c8a831387f04840a2809173c105861034010`.
Those files are imported or executed in place and are not copied into this directory or modified.
`queries.py` calls the preserved `statements.walk` for every statement.
For the keyed form, it replaces only the owner-read fragment with `meaningVectorDocumentReads` or `meaningVectorCommentReads` from application commit `b64d1a76665c37ce5dd4fe10aaecf8c35deb84ff`, `packages/envoy/internal/dispatch/api/search_meaning_vectors.go`.

Document changes:

```diff
-    left join issues i on i.key = a.issue_key
-    join projects p on p.key = a.project_key
+    left join lateral (select * from issues i where i.key = a.issue_key limit 1) i on true
+    join lateral (select * from projects p where p.key = a.project_key limit 1) p on true
```

Comment changes:

```diff
-    left join issues i on i.key = c.issue_key
-    left join artifacts a on a.id = c.artifact_id
-    left join projects p on p.key = a.project_key
+    left join lateral (select * from issues i where i.key = c.issue_key limit 1) i on true
+    left join lateral (select * from artifacts a where a.id = c.artifact_id limit 1) a on true
+    left join lateral (select * from projects p where p.key = a.project_key limit 1) p on true
```

The selected columns remain `v.id`, `v.owner_id` and `walk_distance`, with the same outer `count(*)` and minimum distance.
The source, owner, project, visibility, covered-block and filter predicates remain before the same limit.
The complete generated SQL and per-pair unified diffs are frozen before the full run.

The preserved fixture builder keeps its tables, indexes, rows, random generator, parallel window generation, HNSW `m=16` and `ef_construction=64`.
The wrapper records every builder subprocess and stops on its first nonzero exit, rather than taking the preserved builder's serial graph-build retry.
There is no second attempt.
The full run builds both graphs once, then restarts the same server with 96GB shared buffers and prewarms the same relations as the preserved driver.
Neither pair arm rebuilds or replaces a graph.

## Fixed matrix

|Cases|Forms|Limit|ef_search|
|---|---|---:|---:|
|Document, author 1%, random n=1,2,3|Original and keyed|1000|1000|
|Document, correlated filter, center n=1|Original and keyed|1000|1000|
|The same four document queries|Keyed only|1000|100 and 400|
|Comment, author 1%, random n=1|Original and keyed|3000|1000|

There are 18 statements.
Every statement uses `max_scan_tuples=1`, `scan_mem_multiplier=1`, `iterative_scan=relaxed_order` and `enable_sort=off`.
No other planner switches or work-memory settings are changed for the diagnostic.

Each statement runs once under `EXPLAIN (ANALYZE, BUFFERS, SETTINGS, TIMING ON, VERBOSE, FORMAT JSON)`.
The complete successful or failing output is retained.
Then each statement runs plain 10 times, without executor-node timers.
For each pair, the plain order is A/B, B/A, repeated five times: 10 executions of each form, not 20.
The cost-only pair uses A=ef100 and B=ef400; the join pair uses A=original and B=keyed.
Each observation has a fresh psql session; psql's statement timer excludes connection setup and includes the statement's parse/plan/execute/result transfer.
No extra timed execution or diagnostic retry is made after failure.
Other scheduled observations continue so a failed statement does not discard their evidence.

`idx_tup_read` is sampled before and after each statement, with a forced backend statistics flush and a fresh statistics snapshot.
This is the graph index's tuple counter, not internal HNSW exploration or an owner-probe counter.
The rebuilt graph need not have the lost graph's counters.
The report uses nearest-rank p50 and p95 of exactly 10 successful plain runs; incomplete sets have no percentile.
These are not production percentiles.

## Native smoke and frozen bytes

No runtime proof exists until the native smoke is run.
Both smoke and full execution belong outside the issue pod.
`job.sh smoke` builds the unchanged small fixture, then checks every one of the 18 forms by whole EXPLAIN ANALYZE and by the plain-run protocol.
Each form must execute and its plan must name its slice's HNSW index.
A successful smoke writes `diagnostic/smoke-pass.json`.

The smoke also creates an empty schema with the exact 10x fixture parameters by running the unmodified `fixture.sql`, followed by its unmodified `fixture_finish()` on empty tables.
It creates no 10x owners or windows in that database.
`fixture.sql` calls `setseed(0.25)` immediately before fixed-size center generation, then `setseed(0.5)` immediately before the 30 random and 30 center queries.
No owner count, window generation or scale-dependent random draw occurs inside those query-generation blocks.
The selected author filters are constants; the correlated filter is asker plus the fixed base time minus one day.
The schema-only export must equal the export from the real small fixture byte for byte before a freeze is written.
This equality is a smoke assertion, not an assumed property of a seed.

The freeze contains the four query identities and actual bit strings, the generator's half-vector text, the three actual filter rows, all 18 exact SQL/settings files, the fixed run order, unified SQL diffs and content hashes.
The raw `.bits` files have exactly 1024 ASCII bytes and no newline.
JSON and SQL files use UTF-8; generated JSON ends in one newline.
The original fixture vectors are not substituted or regenerated on the client.

Before the full rebuild, `check-freeze` checks the supplied inventory, hashes and current generator against the frozen SQL and order.
After the rebuild, the harness exports the real 10x fixture's actual inputs and requires byte equality with the prelaunch freeze before prewarming or diagnostics.
A difference refuses the measurement; it does not select another query or rewrite the freeze.

The operator retains the smoke artifacts, copies the smoke's `frozen` directory here unchanged, seals the source and frozen data in a commit whose parent is the preserved-source commit, and has a fresh reader check the exact command, bundle, input hashes and cost before the full launch.
Do not seal seed values in place of the exported bytes.

## Artifacts

The output directory retains:

- `source-check.*`, version/cgroup/cpu files, init/start/stop/shutdown outputs and native exit files.
- `build.stdout`, `build.stderr`, `build.exit`, and `build/commands/*/{command.json,stdin.sql,stdout.txt,stderr.txt,exit.json}` for every fixture-builder child, including parallel ones.
- `cells.txt`, with the preserved builder's counts, graph sizes, build times and prewarm result.
- `postgres.log`, `postgresql.conf` and `run-mode.conf`.
- `diagnostic/commands/*/`, with each exact submitted SQL script, stdout, stderr, native exit and output hashes.
- `diagnostic/actual-inputs.json`, and smoke's `diagnostic/smoke-inputs.json` and schema-only export command.
- `diagnostic/observations/*.json` and `observations.jsonl`, with SQLSTATE, success/failure, index counter endpoints and differences, plain results/times and complete plans.
- `diagnostic/summary.json` and `report.md`, with each statement's 10-run time summary and per-run kept counts and `idx_tup_read`.
- `diagnostic/smoke-pass.json` only after a successful smoke; `failure.json` and mode exit files on handled failure.
- `frozen/` after smoke, with `inputs.json`, raw query bits/half-vectors, filter JSON, exact SQL/settings, `matrix.json`, `plain-order.json`, five `.diff` files, `manifest.json` and `SHA256SUMS`.
- `job.exit`, plus periodic and final `evidence.tar.gz` uploads of the output directory.

Node records expose startup time, total time, rows, loops, relation/index names and every reported buffer/I/O counter.
PostgreSQL startup and total times are inclusive and averaged per loop; nested node times must not be summed as disjoint work.
Node buffer counters can also overlap.
The whole JSON tree remains the authority, including planning/execution time and settings.

A killed process can leave its exit unknown; the raw stdout and stderr are streamed to files rather than held only in memory.
Periodic snapshots limit loss when a hard pod deadline prevents finalization.
The external runner's log, Job/Pod records, image IDs, command, sealed commit, bundle inventory/hash and storage receipts are separate required evidence.
