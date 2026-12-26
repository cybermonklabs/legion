# `cb-meaning-recall` (INFRA-7302): production-backed Go measurement command

This command checks recall@100 of the meaning walks, merges, and keyed reranks against exact full-vector reads over the same readable rows on a marked copy.
It replaces the four-file psql v2 harness (`bb5bbb55b7d492438d0c2ebf6e73852a469900be`, content digest `722dc76e47c9b74a59b0e3caebae4f9d93ee1eac451519bb9a988c46a5459049`).
Historical v2 and its receipts stay in Git as historical evidence and are not proof of the current check.

## 1. Why the Go command replaces psql v2

The published psql v2 command ran a worker pool that claimed different logical searches concurrently, disabled counted statement timeouts, derived pass completion from imported owner row counts, and did not reject an over-allowance required exact case.
The current check requires counted filtered queries to run one logical search at a time with production `A_f`, deadline shares, admission, and real timeout recovery.

This command stages two measurement-only Go files (`//go:build measure`) into an isolated copy of `packages/envoy/internal/dispatch/api`, builds a standalone test binary outside ordinary test discovery, and executes the head's real `meaningQueue`, `meaningSlots`, `meaningItemArm`, and filtered pass/code/walk helpers directly on one exported snapshot.

## 2. Files and version digest

The active check consists of four files in this exact order:

1. `meaning-recall-check.md`
2. `meaning-recall-check.sh`
3. `testdata/api__meaning_recall_check_test.go` (staged to `packages/envoy/internal/dispatch/api/meaning_recall_check_test.go`)
4. `meaning_recall_contract_test.go.txt` (staged to `packages/envoy/internal/dispatch/api/meaning_recall_contract_test.go`)

The check version is the SHA-256 of the raw bytes of those four files concatenated in that order:

```sh
cat meaning-recall-check.md meaning-recall-check.sh testdata/api__meaning_recall_check_test.go meaning_recall_contract_test.go.txt | sha256sum
```

Never hash a Dispatch JSON response envelope.
The launcher verifies the four-file digest, each staged source file, both API copies and the compiled binary SHA-256 before execution; the Go command verifies that the API copies match the four-file source bytes and records all per-file digests and the executable SHA-256 in `evidence.jsonl`.
The historical v2 files `meaning-recall-check.sql` and `meaning-recall-worker.sql` are not invoked by `meaning-recall-check.sh` and are excluded from the active version digest.

The stage holds a mode-0700 `recall-files/` bundle with those four flat basenames because the byte-preserved Go input reads its version files by basename.
The repository keeps the Go input only under `testdata/`; the disposable bundle is not another repository source.

## 3. Staging, building, and running

The launcher provides four explicit operations:

- `meaning-recall-check.sh stage <source-checkout> <new-stage-directory>`: verifies `CB_RECALL_HEAD_SHA` matches `HEAD` and `CB_RECALL_MAIN_SHA` is an ancestor of `CB_RECALL_HEAD_SHA`, archives `packages/envoy` from `<source-checkout>` into `<new-stage-directory>`, copies the two measure-tagged Go files into `internal/dispatch/api`, creates the flat `recall-files/` bundle, and records the head SHA, main SHA, and four-file version digest.
- `meaning-recall-check.sh build <stage-directory>`: compiles `<stage-directory>/meaning-recall.test` with `-tags measure` and records its SHA-256 in `<stage-directory>/recall-binary.sha256`.
- `meaning-recall-check.sh contract <stage-directory>`: runs the non-database contract cases inside `<stage-directory>/meaning-recall.test` with `DISPATCH_TEST_DATABASE_URL`, `DISPATCH_TEST_DATABASE_URL_FROM`, and `LEGION_TEST_PG_DSN` unset so `storetest.RunEager` opens no database.
- `meaning-recall-check.sh run <stage-directory>`: verifies the staged head, main, version digest, and binary SHA-256, then executes `TestMeaningRecallOnMarkedCopy` with test database variables unset.

## 4. Input contract

All inputs come from environment variables.
Every missing or malformed required input (or present-but-empty optional input) is refused before any database connection opens, printing one line `REFUSED|input|<NAME>` and exiting `3`.

| Environment variable | Requirement |
| --- | --- |
| `CB_RECALL_COPY_DSN` | Valid PostgreSQL DSN for the marked copy |
| `CB_RECALL_COPY_HOST` | Valid IP address without zone (`netip.ParseAddr`, `Zone() == ""`) matching `inet_server_addr()` |
| `CB_RECALL_PROD_ADDRESS` | Valid IP address without zone, must differ from `inet_server_addr()` |
| `CB_RECALL_HEAD_SHA` | 40-character lowercase hex SHA of the measured search head |
| `CB_RECALL_MAIN_SHA` | 40-character lowercase hex SHA of the merged `main` ancestor |
| `CB_RECALL_COPY_MULTIPLE` | Finite positive float |
| `CB_RECALL_NEIGHBOUR_PREFIX` | Non-empty prefix of admitted neighbour databases |
| `CB_RECALL_INSTANCE_PREFIX` | Non-empty prefix of `copy_scratch.marker.instance` |
| `CB_RECALL_FROZEN_AT` | RFC3339 or PostgreSQL timestamp of the copy freeze |
| `CB_RECALL_<KIND>_L`, `_D`, `_ONE`, `_X` | Exact base-10 integer match to `store.MeaningGraphKinds` for `ISSUE`, `ASK`, `MESSAGE`, `DOCUMENT`, `COMMENT` |
| `CB_RECALL_DOCUMENT_T`, `_CAP`, `_R` | Exact base-10 integer match to compiled document filtered constants |
| `CB_RECALL_COMMENT_T`, `_CAP`, `_R` | Exact base-10 integer match to compiled comment filtered constants |
| `CB_RECALL_OUT` | Absolute path to a mode-0700 output directory for `evidence.jsonl` (created exclusively mode 0600) |
| `CB_RECALL_FILES` | Absolute path to the stage's flat `recall-files/` bundle (supplied by the launcher) |
| `CB_RECALL_SESSIONS` | Optional; base-10 integer `1..16` (default `16`); parallel exact reference sessions only |
| `CB_RECALL_WORKERS` | Optional; base-10 integer `0..8` (default `8`); `max_parallel_workers_per_gather` for exact reference scans |
| `CB_RECALL_FILTER_SHARE` | Optional; float in `(0, 1)` (default `0.05`) |
| `CB_RECALL_RAISE_GUARD` | Optional; float seconds in `(0, 14400]` (default `14400`); bounds the isolated diagnostic only |
| `CB_RECALL_BINARY_SHA256` | Optional; 64-character lowercase hex SHA verified against the running executable |

## 5. Execution rules and invariants

- **Copy guard on every connection.** Every connection — the snapshot holder, every pooled queue connection (`AfterConnect`), and every exact-reference, plan-check, and diagnostic connection — runs the G1 copy guard before reading any copy data.
- **One exported snapshot.** One `REPEATABLE READ` holder transaction exports `pg_export_snapshot()` and stays open for the whole check. No scratch schema is created on the copy.
- **Readiness stop.** Setup verifies `store.ReadSearchItemsFillDone`, `store.FilteredPassIndexesCurrentSQL`, and `store.ReadMeaningVectorsFillDone`. If any is not ready, the command prints `STOPPED|not_ready|<what>` and `E|...` and exits `4`. Exit `4` is not a verdict and not a qualifying dry run.
- **Queries and cases.** For each of the five kinds (`issue`, `ask_part`, `message_block`, `document_block`, `comment_block`), setup picks 20 queries ordered by `(hashtext(v.id), v.id, v.project_key)` with `e.embedded_at < frozen_at`, plus selective 5% cases for `status`, `author`, and `updated_since` (`written`). For `document_block` and `comment_block`, setup also searches for one required exact case (`status_t`, `author_t`, `written_t`) per filter across every slice above 10,000 copies and every distinct model present in the 20 queries; if no value passes `1..T` readable rows in any eligible slice, it prints `B|kind|filter|no_value|...` with the smallest positive count per slice.
- **Serial counted searches with production bounds.** Every counted search runs one logical search at a time (`logical_search_concurrency: 1`) with `meaningSlots.tryFilteredPlace()` verified free beforehand and one shared meaning slot held for the search. Production `SearchStatementBound` (15 s), `meaningShareReserve` (1 s), `meaningQueueHelpers` (4 helpers + conn 0 every-project, 1 helper + conn 0 one-project), `A_f` (`1 s` document / `4 s` comment), `f` (`3/4` / `7/8`), `R`, `T`, and `FilteredScanTuples` (`1`) remain unchanged. No-project exact items stay queued so derived deadline shares match production.
- **Required exact qualification.** A document or comment filter's required case qualifies only when at least one search shows, for every slice above 10,000 copies in scope, that the production queue took the extended-budget place (`Admitted`), its count pass ended `ok` within `R` (`Ready`), the pass time `P` stayed within the pass deadline, the count is at most `T`, and the slice's `read_codes` statement completed within the slice's recorded allowance. Qualification is never inferred from counts alone.
- **Independent exact references.** Exact full-vector top-100 reads run in parallel across up to `CB_RECALL_SESSIONS` guarded connections on the same exported snapshot using the production arm joins, `meaningVectorSourceRead`, `arm.live`, `arm.readable`, and `arm.filters`, breaking ties by `(distance, project, id)`.
- **Negative controls.** Every judged passing form runs a control: for filtered `issue`, `ask_part`, and `message_block`, first `noshort` (`exactWhenShort = false`) at the counted depths, then halving `L` and `D` down to `10`; for all other judged forms, halving `L` and `D` down to `10`. A form whose control never misses the floor (`mean >= 0.99` and `lowest >= 0.94`) becomes `no_proof`.
- **Isolated marked-query diagnostic.** For each document or comment form that produced at least one `filter_budget` answer, only the first marked query in pick order runs again alone under raised bounds: actual slice copy counts set `FilteredScanTuples`, `hnsw.scan_mem_multiplier` (up to pgvector's 1000 ceiling) and `work_mem` (`256 MB`), `R` above live rows, and search/pass/slice allowances above the remaining 4 h safety guard (capped to PostgreSQL's `int32` millisecond limit). All overrides restore via `defer` and never touch counted or required exact searches. Because pgvector exposes no SQL counter for internal HNSW scan-memory or tuple-visit stops (`EXPLAIN` `Actual Rows` counts returned rows, not HNSW visits), any short diagnostic walk that omits passing rows or retains `filter_budget`, as well as any timeout, guard stop, or remaining bound stop, is recorded as `diagnostic_inconclusive` (`no_proof`) rather than claiming graph exhaustion. Sampled query identity and completed passing, walked, and omitted row lists are retained in `evidence.jsonl` for architect review. Only a completed diagnostic run whose passing-row comparison proves completeness with no mark passes the diagnostic.

## 6. Output lines, exit codes, and verdict precedence

- Exit `0`: check completed and printed `V|<verdict>` and `E|wall_seconds|<n>|exit|0|version|<hash>`.
- Exit `3` with `REFUSED|input|<name>`: refused input before any database read.
- Exit `4` with `STOPPED|not_ready|<what>` and `E|...|exit|4|...`: copy fill or pass index not ready.
- Exit `2` or `3` with `ERROR|...` and no `V` line: harness, version, guard, or runtime error (no result).

Public stdout prints only SHAs, counts, slice size ranks, recall values, settings, and seconds (`M`, `N`, `H`, `F`, `B`, `R`, `C`, `D`, `K`, `A`, `L`, `Q`, `Z`, `U`, `S`, `T`, `V`, `E`).
No query text, row ID, or vector is printed to stdout; full row and diagnostic evidence stays in mode-0600 `$CB_RECALL_OUT/evidence.jsonl`.

`V` precedence is fixed: `miss`, then `invalid`, then `no_proof`, then `pass`.

```
M|head|<sha>|main|<sha>|multiple|<n>|version|<sha256 of the four files>
N|kind|rows_by_partition_stats
H|kind|rows_cut_from_pick|rows_cut_from_sample|picked_queries_at_or_after_frozen_at
F|kind|case|sample_rows|sample_rows_passing|t||candidates_tested|one_project_slice
B|kind|filter|no_value|t|values_counted|<slice>:<smallest_passing_count>,...
R|kind|case|form|query|hits|k|merge_rows|merge_rows_found|rows_within_bound|short_walks|short_walks_read_exactly|filter_budget|code_reads
C|kind|case|form|control|query|hits|k|merge_rows|short_walks
D|kind|case|form|control|L|D|ef_search|queries|mean|lowest|floor
K|kind|case|form|L|D|ef_search|crossover|slices_walked|slices_exact|walked_without_graph|graphs_not_as_specified|slices_reading_graph|default_rows|queries|queries_walked|mean|lowest|control|ctl_L|ctl_D|ctl_ef_search|ctl_mean|ctl_lowest|verdict|t|cap|t_class|reason
A|kind|case|form|L|D|ef_search|t|cap|queries|mean|lowest|queries_marked|fullest_slice_rows|diagnostic_controls|omitting_diagnostics|inconclusive_diagnostics
L|kind|case|form|query|slice|copies|walk_rows|passing_rows|mark_stayed|path
Q|kind|case|form|query|slice|copies|how|walk_rows|||elapsed_ms|t_count|t|filter_budget|pass
Z|kind|case|form|walks|short_walks|short_whole|short_read_exactly|bound_reads|exact_read_seconds|exact_read_ms_max|code_reads|capped_walks|filter_budget_walks
U|kind|case|form|counted_walk_session_seconds|control_walk_session_seconds|diagnostic_seconds
S|hnsw.max_scan_tuples|hnsw.scan_mem_multiplier|work_mem_kb|max_parallel_workers|max_worker_processes|max_connections
T|phase|seconds   (setup, counted walks, exact references, controls, diagnostics, total)
V|verdict
E|wall_seconds|n|exit|status|version|<sha256>
REFUSED|input|<name>
STOPPED|not_ready|<what>
```
Forms whose 20 answers are all marked `filter_budget` print `A` lines and do not enter `V` unless `invalid` or `no_proof` from the diagnostic.

## 7. Cold-time forecast and three distinct clocks

Three clocks stay separate:

1. **Counted queries and required exact cases:** production `15 s` search deadline, `A_f` (`1 s` document / `4 s` comment), `f`, and derived shares — never overridden.
2. **Isolated diagnostic:** bounded by the 4 h (`14,400 s`) Job safety guard — never applied to counted queries.
3. **Whole-attempt Job bound:** the architect-posted cold forecast plus 30 minutes under INFRA-9502's instance-life fit rule.

The older psql v2 forecast (`222 min` expected / `252 min` Job bound) does **not** qualify this command because counted logical searches now run serially (`1` search at a time, at most `5` connections every-project / `2` one-project) rather than `16` concurrent logical queries.
With all six required exact cases present, counted logical searches total `1,040` (`840` filtered).
A coarse deadline-saturation ceiling for counted searches alone is `1,040 × 15 s = 260 min` before setup, exact references, controls, and diagnostics; actual cold wall time depends on unmeasured 10x copy owner-table/cache residency, serial setup enumeration, control depth steps, and exact-reference worker contention, and is not yet established by runtime measurement.
