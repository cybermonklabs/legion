# `cb-meaning-recall` (INFRA-7302): production-backed Go measurement command

This command checks recall@100 of the meaning walks, merges, and keyed reranks against exact full-vector reads over the same readable rows on a marked copy.
It replaces the four-file psql v2 harness (`bb5bbb55b7d492438d0c2ebf6e73852a469900be`, content digest `722dc76e47c9b74a59b0e3caebae4f9d93ee1eac451519bb9a988c46a5459049`).
Historical v2 and its receipts stay in Git as historical evidence and are not proof of the current check.

The separate `observe` operation measures a fixed setup/inventory/reference manifest without judging recall.
It is not a phase selector for `run`, a smaller passing check, a campaign qualification, or a replacement for the full command below.

## 1. Why the Go command replaces psql v2

The published psql v2 command ran a worker pool that claimed different logical searches concurrently, disabled counted statement timeouts, derived pass completion from imported owner row counts, and did not reject an over-allowance required exact case.
The current check requires counted filtered queries to run one logical search at a time with production `A_f`, deadline shares, admission, and real timeout recovery.

This command stages two measurement-only Go files (`//go:build measure`) into an isolated copy of `packages/envoy/internal/dispatch/api`, builds a standalone test binary outside ordinary test discovery, and executes the head's real `meaningQueue`, `meaningSlots`, `meaningItemArm`, and filtered pass/code/walk helpers directly on one exported snapshot.

## 2. Files and version digest

The active check consists of four files in this exact order:

1. `meaning-recall-check.md`
2. `meaning-recall-check.sh`
3. `api__meaning_recall_check_test.go` (staged to `packages/envoy/internal/dispatch/api/meaning_recall_check_test.go`)
4. `meaning_recall_contract_test.go.txt` (staged to `packages/envoy/internal/dispatch/api/meaning_recall_contract_test.go`)

The check version is the SHA-256 of the raw bytes of those four files concatenated in that order:

```sh
cat meaning-recall-check.md meaning-recall-check.sh api__meaning_recall_check_test.go meaning_recall_contract_test.go.txt | sha256sum
```

Never hash a Dispatch JSON response envelope.
The launcher verifies the four-file digest and compiled binary SHA-256 before execution; the Go command verifies that the staged files match the four-file source bytes and records all per-file digests and the executable SHA-256 in `evidence.jsonl`.
The historical v2 files `meaning-recall-check.sql` and `meaning-recall-worker.sql` are not invoked by `meaning-recall-check.sh` and are excluded from the active version digest.

These four files build at the search head `4afd6573632c7d80beacb4f4c60c6ad6ca369634`. A later head can build them only while it keeps the functions that the check calls, with the same parameters, and while every test file of its `internal/dispatch/api` package compiles, because the build compiles them all. `5a236ff0e294e4b7a476535dc02fefeb41503ef3` is a head that cannot build them: one of its own tests does not compile.
They do not build at `46027419e57db885f8511e2a923dab104cf705cc`, the server of INFRA-9502's dry run: another set of the four files, content version `0a40206eb06db1170fb795fbbac2a1341dd5535953a319de0d13f025cb272af1`, is for that server only.

This is version 5 of the check. Do not compare its scores and verdicts with those of versions 2, 3 and 4 where one of these plays a part:

- **Rows tied with the 100th.** Version 2 (`d6005d3534f485dde4dddbdb278c782978ac0dbb53b03bf3eee38b172f71b52c`) counted such a row of the walk as missed where its own order, by project and id, put the row after the 100th.
- **A row that a walk held twice.** Version 2 counted it as two rows.
- **A form or a control exactly at 0.99.** Versions 2 and 3 could put it below the floor.
- **A walk of 100 rows whose reference was cut short** (section 5). Versions 2 and 3 divided by the rows of that reference. Version 4 did not judge that score, but its `K` and `A` lines still printed it.
- **A walk with fewer rows than its reference.** Versions 2, 3 and 4 called its form `invalid`, with the reason `run_not_found_again`. This version scores it, so the form can be a `miss`.

A control can change from `missed` to `met` in this way. On one copy, the control `halving_2` of `comment_block|status|one` had a mean of 0.9895 in version 2, and 0.9905 in version 3 (`8b810b952719ab4747f925c2dc7ccbe4c121a0412734962b608e6a20f7739d00`; for the dry run's server `a98d84a3b64b88d442d9c9698019119b1b970dd3a770a7c21e9c4f420050b3f0`).

## 3. Staging, building, and running

The launcher provides six explicit operations:

- `meaning-recall-check.sh stage <source-checkout> <new-stage-directory>`: verifies `CB_RECALL_HEAD_SHA` matches `HEAD` and `CB_RECALL_MAIN_SHA` is an ancestor of `CB_RECALL_HEAD_SHA`, archives `packages/envoy` from `<source-checkout>` into `<new-stage-directory>`, copies the two measure-tagged Go files into `internal/dispatch/api`, and records the head SHA, main SHA, and four-file version digest.
- `meaning-recall-check.sh build <stage-directory>`: compiles `<stage-directory>/meaning-recall.test` with `-tags measure` and records its SHA-256 in `<stage-directory>/recall-binary.sha256`.
- `meaning-recall-check.sh contract <stage-directory>`: runs the non-database contract cases inside `<stage-directory>/meaning-recall.test` with `DISPATCH_TEST_DATABASE_URL`, `DISPATCH_TEST_DATABASE_URL_FROM`, and `LEGION_TEST_PG_DSN` unset so `storetest.RunEager` opens no database.
- `meaning-recall-check.sh run <stage-directory>`: verifies the staged head, main, version digest, and binary SHA-256, then executes `TestMeaningRecallOnMarkedCopy` with test database variables unset.
- `meaning-recall-check.sh observe-contract <stage-directory>`: runs only the six observation non-database contract roots with the same test database variables unset.
- `meaning-recall-check.sh observe <stage-directory>`: applies the same source, staged-head/main, absolute-path executable and digest checks as `run`, then selects exactly `^TestMeaningRecallObservationOnMarkedCopy$`.
  It never selects `TestMeaningRecallOnMarkedCopy`, invokes the full `measure`/`report`/`judge` path, or prints a qualifying `V` or `E` line.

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
| `CB_RECALL_FILES` | Absolute path to the four check files (supplied by the launcher) |
| `CB_RECALL_SESSIONS` | Optional; base-10 integer `1..16` (default `16`); parallel exact reference sessions only |
| `CB_RECALL_WORKERS` | Optional; base-10 integer `0..8` (default `8`); `max_parallel_workers_per_gather` for exact reference scans |
| `CB_RECALL_FILTER_SHARE` | Optional; float in `(0, 1)` (default `0.05`) |
| `CB_RECALL_RAISE_GUARD` | Optional; float seconds in `(0, 14400]` (default `14400`); bounds the isolated diagnostic only |
| `CB_RECALL_BINARY_SHA256` | Optional; 64-character lowercase hex SHA verified against the running executable |

## 5. Execution rules and invariants

- **Copy guard on every connection.** Every connection — the snapshot holder, every pooled queue connection (`AfterConnect`), and every exact-reference, plan-check, and diagnostic connection — runs the G1 copy guard before reading any copy data.
- **One exported snapshot.** One `REPEATABLE READ` holder transaction exports `pg_export_snapshot()` and stays open for the whole check. No scratch schema is created on the copy.
- **Readiness stop.** Setup verifies `store.FilteredPassIndexesCurrentSQL` and `store.ReadMeaningVectorsFillDone`. If either is not ready, the command prints `STOPPED|not_ready|<what>` and `E|...` and exits `4`. Exit `4` is not a verdict and not a qualifying dry run. The server no longer runs the one-time fill of `search_items`, so the check does not test that this table is complete: whoever makes the copy fills it.
- **Queries and cases.** For each of the five kinds (`issue`, `ask_part`, `message_block`, `document_block`, `comment_block`), setup picks 20 queries ordered by `(hashtext(v.id), v.id, v.project_key)` with `e.embedded_at < frozen_at`, plus selective 5% cases for `status`, `author`, and `updated_since` (`written`). For `document_block` and `comment_block`, setup also searches for one required exact case (`status_t`, `author_t`, `written_t`) per filter across every slice above 10,000 copies and every distinct model present in the 20 queries; if no value passes `1..T` readable rows in any eligible slice, it prints `B|kind|filter|no_value|...` with the smallest positive count per slice.
- **Serial counted searches with production bounds.** Every counted search runs one logical search at a time (`logical_search_concurrency: 1`) with `meaningSlots.tryFilteredPlace()` verified free beforehand and one shared meaning slot held for the search. Production `SearchStatementBound` (15 s), `meaningShareReserve` (1 s), `meaningQueueHelpers` (4 helpers + conn 0 every-project, 1 helper + conn 0 one-project), `A_f` (`1 s` document / `4 s` comment), `f` (`3/4` / `7/8`), `R`, `T`, and `FilteredScanTuples` (`1`) remain unchanged. As in production, one exact statement can read several small projects of a kind.
- **Required exact qualification.** A document or comment filter's required case qualifies only when at least one search shows, for every slice above 10,000 copies in scope, that the production queue took the extended-budget place (`Admitted`), its count pass ended `ok` within `R` (`Ready`), the pass time `P` stayed within the pass deadline, the count is at most `T`, and the slice's `read_codes` statement completed within the slice's recorded allowance. Qualification is never inferred from counts alone.
- **Independent exact references.** Exact full-vector reads run in parallel across up to `CB_RECALL_SESSIONS` guarded connections on the same exported snapshot using the production arm joins, `meaningVectorSourceRead`, `arm.live`, `arm.readable`, and `arm.filters`. One read serves every query of a case, in both forms. It has no row limit: for each query it returns every row that is no farther than the walk's own 100th row, or every row where the walk returned fewer than 100. The check keeps the first 100 of these rows, ordered by `(distance, project, id)`, and each row tied with the 100th. So the ties need no second read and no wider one. In a document or comment slice above 10,000 copies, the read leaves out each window that has no graph bits. The server gives none to a window that repeats another window of its owner word for word, so no walk can return it. A smaller slice is read exactly, by the server and by the reference, with those windows.
- **Recall at 100.** The reference is the exact read's first 100 rows with ties: each row that this read may return and that is no farther from the query than its 100th row (`fetch first 100 rows with ties`). Recall at 100 is the number of different rows of the walk's top 100 that stand in the reference, divided by 100, or by the number of the exact read's rows where it has fewer. INFRA-7165's architect approved these words: dispatch://INFRA-7302/comment/e47354e0-e36b-4c27-ac77-93c0b114e1b6. The controls are scored in the same way. A walk with fewer rows than its reference is scored like any other: one that returns 50 rows of a reference of 100 gives 0.5. Where a walk returned 100 rows and the exact read has fewer, the reference was cut short: this read stops at the distance of the walk's 100th row, and the walk held a row twice or a row that the read does not return. The number of its rows is then no divisor, and the form is `invalid`. `mean` and `lowest` are then empty on its `K` line, on its `A` line and, after a stop, on its `P` line. The `Mean` and `Low` of its `form` record in `evidence.jsonl` are no score. On the `R` and `C` lines, `hits` is that number of rows and `k` is the divisor. The `exact` records in `evidence.jsonl` hold the reference with its ties, so a query can have more than 100 rows there.
- **Floor.** A form or a control meets the floor where its mean is at least 0.99 and none of its queries is below 0.94. A value less than `1e-9` below its limit counts as at the limit, because a sum of recalls is rounded: twenty queries at 0.99 give a mean just under it. The floor is tested before the numbers are rounded for print: a query with 46 of 49 has 0.9388, which prints as `0.94` beside `miss`.
- **Reasons.** The `K` line names one reason, and a later one takes the place of an earlier one. The queries are judged in order. For each, `graph_or_plan` comes first, then `search_failed`, then `run_not_found_again`, which means only that the exact read did not find a row that the walk returned. A search that failed returned no row. Its form is `invalid`, never a `miss`, although the 0 of that query stands in the form's mean. `reference_cut_short` is given only to a form that is not `invalid` already. After that, `required_exact_not_completed` or `no_value_unproved` takes the place of any reason in each form of a kind and filter whose required case did not qualify, and `diagnostic_inconclusive` in a form whose diagnostic proved nothing. A `miss` stays a `miss` under each of these.
- **Negative controls.** Every judged passing form runs a control: for filtered `issue`, `ask_part`, and `message_block`, first `noshort` (`exactWhenShort = false`) at the counted depths, then halving `L` and `D` down to `10`; for all other judged forms, halving `L` and `D` down to `10`. A form whose control never misses the floor (`mean >= 0.99` and `lowest >= 0.94`) becomes `no_proof`.
- **Isolated marked-query diagnostic.** For each document or comment form that produced at least one `filter_budget` answer, only the first marked query in pick order runs again alone under raised bounds: actual slice copy counts set `FilteredScanTuples`, `hnsw.scan_mem_multiplier` (up to pgvector's 1000 ceiling) and `work_mem` (`256 MB`), `R` above live rows, and search/pass/slice allowances above the remaining 4 h safety guard (capped to PostgreSQL's `int32` millisecond limit). All overrides restore via `defer` and never touch counted or required exact searches. Because pgvector exposes no SQL counter for internal HNSW scan-memory or tuple-visit stops (`EXPLAIN` `Actual Rows` counts returned rows, not HNSW visits), any short diagnostic walk that omits passing rows or retains `filter_budget`, as well as any timeout, guard stop, or remaining bound stop, is recorded as `diagnostic_inconclusive` (`no_proof`) rather than claiming graph exhaustion. Sampled query identity and completed passing, walked, and omitted row lists are retained in `evidence.jsonl` for architect review. Only a completed diagnostic run whose passing-row comparison proves completeness with no mark passes the diagnostic.
- **Interruption.** `SIGINT` or `SIGTERM` cancels the check's root context through `signal.NotifyContext`, the same root cancellation that `observe` uses, so a finite attempt limit can stop the check cleanly. `meaning-recall-check.sh run` and `observe` replace the launcher's shell with the check, so a signal sent to the launched process reaches the check and the launcher's exit is the check's. A signal that comes while the shell still verifies the staged files ends the launcher with exit `143` (`130` for `SIGINT`) once the command it is running returns, before any connection opens and with no record. The check registers its `connections`, `setup`, `exact_references`, `negative_controls`, `isolated_diagnostics` and `report` units before it connects. When setup completes, it adds one counted unit per kind, case, form and query (`<graph>_<case>_<form>_<query>`, where `<graph>` is `issue`, `ask`, `message`, `document` or `comment`); an interruption before then names no counted unit. After the signal, no further unit starts, and pgx closes the connection of each statement in progress and sends PostgreSQL a cancel request for it. A counted search that the signal interrupted is neither added to its form nor retained as `counted`, and a diagnostic that it interrupted prints no `L` line and retains no `diagnostic` record. The check then closes the queue pool, the exported-snapshot holder and its direct connections, and waits at most 20 s for all of them together to end. It retains a `cancellation` record with the signal and `connections_closed`, which is `false` if that limit ran out, and writes each registered unit as `completed`, `incomplete` or `unstarted`: privately as `unit` records and one `manifest`, and publicly as `O|unit`, `O|count` and `O|summary` lines. Before these lines it prints the `P` lines that the next point describes. It prints no `V` line and exits `5`. The report's lines (`C`, `Q`, `K`, `A`, `Z`, `U`, `S`) and the `V` line are printed together, only after the `report` unit completed. A signal during the report therefore ends the check with exit `5`, no verdict and none of those lines; the evidence can hold the `form` records retained before the signal, and the `report` unit is then `incomplete`. Until it exits, the check ignores a repeated `SIGINT` or `SIGTERM`; `SIGKILL` still ends it. An interrupted unit can already have printed or retained part of its work, such as a control's `D` lines; its `incomplete` state decides, and no such line is a result of the check. The check does not confirm in PostgreSQL that a statement ended, so the `cancellation` record keeps `server_terminal_state: unknown`. Without a signal the check writes no unit record, and the counted allowances and deadlines, the required exact cases, the diagnostic and its 4 h guard are unchanged.
- **What a stopped check had finished.** After the signal the check prints one line `P|kind|case|form|queries|mean|lowest|below_floor` for each kind, case and form whose counted walks and exact references had all ended. A form that was only partly read gets no line, and neither does a kind for which the check picked no query. The exact references start after the last counted walk, so a signal during the counted walks leaves no `P` line. `queries`, `mean` and `lowest` come from the function that scores the `K` line. `queries` counts each query whose answer has no `filter_budget` mark. The mean and the lowest leave out such a query where its exact read has no row, so they can stand for fewer queries than `queries` says; where that is each of them, both are empty. `below_floor` is `1` where the mean is under 0.99 or a query is under 0.94, else `0`. Where a reference was cut short, the form would be `invalid`, and `mean`, `lowest` and `below_floor` are empty. **A `0` is no pass:** the control may not have run, and the form can still be `invalid`, for example because the exact read did not find a row that the walk returned. A `1` is no verdict either: a failed search can bring its form below the floor, and that form would be `invalid`, not a `miss`. Where every answer of a form is marked `filter_budget`, no query is judged: `queries` is `0`, `mean` and `lowest` are empty, and `below_floor` is `0`.
- **How long a stop takes.** At most 25 s from the signal, plus the time to write the records; it stays below 30 s, the Kubernetes default grace period, only while that writing takes less than 5 s. A caller that sends `SIGKILL` later should wait at least 60 s. The time has three parts, one after the other. (1) The work in progress returns, within 5 s. Each blocked statement fails at once. A queue connection that was between two statements sends one `rollback` and waits for its answer: first the queue's helpers together, then the search's own connection, so two round trips. Production sends those rollbacks without a deadline, so 5 s after the signal the check ends every wait on a queue connection, and a server that has stopped answering cannot hold it. A report in progress stops at its next form. (2) The connections close, within 20 s for all of them, not 20 s each. The holder closes first and waits for nothing. pgx closes the connections of failed statements together, and gives each one 15 s from its failure for its cancel request and the end of its session. The pool can also wait up to a minute for a connection that it is still opening, and the 20 s limit cuts that wait. (3) The `P` lines and the records are written: with the largest set of cases, 52 forms and 1,040 counted units, about 2,150 lines to stdout and 1,050 records to the evidence file, the last of them a `manifest` that names every unit again. Nothing bounds this part: a full disk, or a reader that has stopped reading stdout or stderr, holds the check until the caller's `SIGKILL`. After a `SIGKILL`, unit records can be missing, and the caller must record the check as incomplete. `observe` keeps its own cleanup, which this bound does not describe.

## 6. Output lines, exit codes, and verdict precedence

- Exit `0`: check completed and printed `V|<verdict>` and `E|wall_seconds|<n>|exit|0|version|<hash>`.
- Exit `3` with `REFUSED|input|<name>`: refused input before any database read.
- Exit `4` with `STOPPED|not_ready|<what>` and `E|...|exit|4|...`: copy fill or pass index not ready.
- Exit `2` or `3` with `ERROR|...` and no `V` line: harness, version, guard, or runtime error (no result).
- Exit `5` with a `P` line for each form that had finished, `O|unit`, `O|count`, `O|summary|incomplete|measurement_only|version|<hash>` and `E|...|exit|5|...`, and no `V` line: interrupted by `SIGINT` or `SIGTERM` before the report completed (no result; section 5).

Public stdout prints only SHAs, counts, slice size ranks, recall values, settings, and seconds (`M`, `N`, `H`, `F`, `B`, `R`, `C`, `D`, `K`, `A`, `L`, `Q`, `Z`, `U`, `S`, `T`, `V`, `E`), and after an interruption the recall values of the finished forms in `P` lines and the unit identities, states and counts in `O` lines.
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
P|kind|case|form|queries|mean|lowest|below_floor                         (interruption only)
O|unit|<unit>|<phase>|rank|0|state|<state>|seconds|<n>|reason|<reason>   (interruption only)
O|count|<unit>|rows|<n or unknown>                                       (interruption only)
O|summary|incomplete|measurement_only|version|<sha256>                   (interruption only)
REFUSED|input|<name>
STOPPED|not_ready|<what>
```
On a `Q` line, `elapsed_ms` of a slice that was read exactly is the time of its statement, not of the slice: one statement can read several projects, and each of them shows the statement's time.
On a `Z` line, `exact_read_seconds` counts each statement once, also the one for a slice that has no graph, and `exact_read_ms_max` is the longest of them. One read is missing from both: where the graph of an issue, ask or message slice changed during a search, the server reads that slice exactly in place of the walk, and the check shows it as `read_exactly_short` with a time of 0. `bound_reads` counts the slices that are small enough to be read exactly, each once for each query: 20 queries over 10 such slices give 200.
On a `K` line, as on a `P` line, `queries` counts each query whose answer has no `filter_budget` mark, also one whose exact read has no row. That query has no score, so `mean` and `lowest` can stand for fewer queries than `queries` says. Its `R` line shows `k` as `0`, and the form's `D` lines, where a control ran, count only the queries with a score. `queries` on an `A` line counts only those too, among the marked answers.
Forms whose 20 answers are all marked `filter_budget` print `A` lines and do not enter `V` unless `invalid` or `no_proof` from the diagnostic.

## 7. Cold-time forecast and three distinct clocks

Three clocks stay separate:

1. **Counted queries and required exact cases:** production `15 s` search deadline, `A_f` (`1 s` document / `4 s` comment), `f`, and derived shares — never overridden.
2. **Isolated diagnostic:** bounded by the 4 h (`14,400 s`) Job safety guard — never applied to counted queries.
3. **Whole-attempt Job bound:** the architect-posted cold forecast plus 30 minutes under INFRA-9502's instance-life fit rule.

The older psql v2 forecast (`222 min` expected / `252 min` Job bound) does **not** qualify this command because counted logical searches now run serially (`1` search at a time, at most `5` connections every-project / `2` one-project) rather than `16` concurrent logical queries.
With all six required exact cases present, counted logical searches total `1,040` (`840` filtered).
A coarse deadline-saturation ceiling for counted searches alone is `1,040 × 15 s = 260 min` before setup, exact references, controls, and diagnostics; actual cold wall time depends on unmeasured 10x copy owner-table/cache residency, serial setup enumeration, control depth steps, and exact-reference worker contention, and is not yet established by runtime measurement.

## 8. Private evidence lifetime

Keep each attempt's private evidence volume, required private bytes and complete actual-outcome evidence until the INFRA-6722 root architect records last use for that attempt. This applies to every attempt, failed attempts included. Last use means that no testing, review, diagnosis, comparison, collection retry or acceptance by any consumer still needs the volume. Acceptance of the producer's work alone is not last use for its consumers.

Before deletion, preserve the public source files, run/source/executable identities, content digests and non-private outcome receipts in a durable record outside the volume. Issue-pod staging is not that record. An existing authorized worker verifies the attempt identity, deletes only that attempt's volume and then records the deletion receipt. Keep the volume until all these conditions hold.

If work stops before last use, return the preservation-or-destruction question through the root to the person and keep the root open until custody is settled. This endpoint sets no calendar expiry and authorizes no new custodian, second raw-evidence copy, reader, resource, real run, production copy or deletion now. All existing evidence and remaining execution prerequisites still apply.

Authority: the selected option of dispatch://INFRA-6722/ask/11532bc9-cfd5-4b9c-ae70-ae048542eecf and its checked application at dispatch://INFRA-6722/comment/5e0e9698-f294-44be-80c6-bfe9cf2240d1.

## 9. Separate observation manifest

The `observe` entry point uses the same four files, staged Go names, source-byte version, executable receipt and API working directory.
Any byte change requires a new content digest, campaign filename-map digest and executable identity.
There is no fifth source input or additional output artifact.
The earlier content version `e8d8da79259325e68c3e5f93851f26b12ac5d89b18ac10f8ea13f495f210414b` does not identify these observation bytes.
The ordered concatenation in section 2 defines the current content version without a self-referential embedded digest.

### Inputs and scope

All section 4 inputs and production-constant checks still apply.
The observation additionally requires:

| Environment variable | Requirement |
| --- | --- |
| `CB_RECALL_COPY_MULTIPLE` | Numerically exactly `10`; no multiple-1 substitute |
| `CB_RECALL_OBSERVATION_ATTEMPT` | Non-private attempt identity matching `[A-Za-z0-9][A-Za-z0-9_.-]{0,127}` |
| `CB_RECALL_OBSERVATION_CACHE` | `unknown`, `cold_asserted` or `warm_asserted`; recorded as an unverified caller assertion |
| `CB_RECALL_OBSERVE_DEADLINE` | Optional float seconds in `[0.001,3600]`, default `3600`; a duration from observation start, not an absolute timestamp |

These inputs are validated before a connection opens.
The copy guard checks the marked host, non-production address, database and prefixes on every connection.
Shape A, frozen-writer state and the supplied multiple remain target-contract obligations; the source does not discover or certify a cloud shape.
The observation uses one exported snapshot and no scratch schema.
It enforces a mode-0700 output directory and creates mode-0600 `$CB_RECALL_OUT/evidence.jsonl` exclusively.

### Deterministic work

The manifest order is:

1. Time connection opening, readiness and `ownerRead` separately.
   `ownerRead` uses the existing `pg_prewarm` or owner-relation read behavior and records that warming prelude.
2. Read each kind's catalog/slice/reach state in production arm order: issue, ask, message, document, comment.
   Rank slices by descending production reach `Copies`, then ascending project key.
   Retain reach `Copies` as `catalog_estimate_or_capped_count`, never as a completed exact cardinality.
   Production reach uses partition statistics, or a bound-capped count for unanalyzed/default partitions.
3. Register and run one exact copy count per discovered kind/project slice.
   For document/comment slices whose production reach `Copies > 10000`, also count distinct non-null status, author and written values using `mrOwnerOf`, the existing `arm.reads` owner joins and `mrBits`.
   Each distinct count is its own unit.
4. For each kind, time the unchanged `pickQueries` selection separately.
   Retain the selected query models and counts, plus one unit per eligible document/comment slice for window counts by selected model using the same owner joins/bits predicate.
   Time ordinary filter sampling separately through the extracted ordinary portion of `pickCases`; do not invoke `requiredCase`.
5. Select the eligible document slice with the largest completed exact copy count; break ties by ascending project key.
   If any eligible exact cardinality is unknown, do not claim that a known slice is largest.
   Sample that slice's ordinary author filter through the same hash threshold, freeze predicate, share target and deterministic value ordering as the ordinary full-check sampling.
   Its sample denominator uses the selected slice's existing production reach count.
6. With all twenty existing selected document queries, run twenty `every` searches followed by twenty `one` searches.
   The `one` scope is the selected project; the `every` scope remains every readable project.
   Reuse `mrDepth` and `search` with no raised bounds.
   Logical-search concurrency remains one and the production `15 s`, `A_f`, `R`, `T`, helpers, reserve, admission and slice allowances are unchanged.
   A production search error is an incomplete prerequisite, not a successful zero-row search.
7. Only after all forty prerequisites complete without a search error, run one `reference` call containing all twenty queries and both forms.
   This is the existing grouped full-vector scan, not a one-query reference.
   Its elapsed time is conditional on owner prewarm, inventory, query/filter sampling and all forty searches.

Missing eligible slice, author sample or twenty-query set is `unavailable`, with no substitute dataset.
An interrupted unit is `incomplete`; admission after cancellation/deadline is `refused`; unreached known units stay `unstarted`.
Counts use JSON `null` and public `unknown` until a completed operation supplies a value, so unknown is distinct from exact zero.
Completed independent counts remain retained if later work stops.
Slice-dependent units cannot be enumerated until that kind's catalog read succeeds; an uncompleted catalog unit leaves that child inventory unknown.
The partial setup is always `prepare_complete: false` and proves no `no_value`.

### Cancellation, statements and teardown

An internal deadline and `signal.NotifyContext` for `SIGINT`/`SIGTERM` cancel observation work.
Inventory, setup and reference statements receive a server `statement_timeout` derived from remaining observation time.
The pgx trace gate refuses a new statement or batch after the shared deadline or cancellation.
Counted searches retain their production statement/search allowances; the observation context may interrupt one as incomplete rather than silently shorten a successful search.
The existing production queue stop joins its helpers before returning.
Setup/reference and pooled queue connections are guarded, and each records attempt, role, guarded instance/database/address, PID and `backend_start` before observation reads.
The connection startup sets a bounded `application_name` containing an attempt digest and role, and private identity records also retain the database user.
If a connection opens but guard/identity collection fails, a separate pending `connection_opened` record retains the available PID/application identity; no work proceeds on it and missing identity remains unknown.

Teardown closes the pool and every recorded connection.
An explicit rollback is attempted only while statement admission is still open; after the observation stop, closing the connection requests implicit transaction cleanup without starting another SQL statement.
Private records keep cancellation, rollback, backend-end and collection-readiness categories separate.
Local pgx close, pool return or rollback does not establish server termination.
Every backend-end record therefore keeps `server_terminal_state: unknown` and requires independent exact-identity confirmation.
The source never permits host resume, issues a broad backend selector, grants a permission, or cancels another backend.

### Output and consumer boundary

Observation evidence kinds are prefixed `observation_`, with identity schema `a56-observation-v1` and mode `measurement_only`.
They never emit the full check's `identity`, `snapshot`, `queries`, `counted`, `exact`, `form` or `control` kinds.
The private filename remains `evidence.jsonl`, matching the current collector allowlist.
Rows, projects, author values, models, query IDs, vectors and backend identities remain private.
Public `O|unit`, `O|count`, `O|reach`, `O|summary` and `O|end` lines contain only unit identities, ranks, counts, states, sanitized reasons, times and source version.
There is no `V` line and no qualifying `E` completion.
Exit `0` means the scheduled observation manifest finished, possibly with explicitly unavailable units; it is never recall success.
Exit `5` means incomplete work or retained-output/cleanup failure; exit `3` is pre-read input refusal and exit `2` is identity/output setup failure.

The existing consumer at `708c27c3e0ac5e927fd52b17165e757ba91c0cf8` has no observation dispatcher, typed receipt or independent backend-end confirmation.
Its wrapper always selects `run`; its public filter does not transport `O|` records and its recall receipt requires the full qualifying evidence and `V|pass`/`E` set.
These checks must not be relaxed to accept an observation.
The proposed consumer path must explicitly select `observe`, retain raw manifest/stdout/stderr privately on the same attempt claim, and return separately typed public observation, terminal and collection receipts.
The current consumer custody refusal remains intact.

### Scheduling proposal, not runtime authority

Sixty minutes of observation work plus a separate thirty-minute stop/collection reservation is an uncalibrated discretionary cutoff.
It is not expected duration, a full-check `recall-time`, a cold-on-A upper bound, a new copy lifetime, or a guaranteed cleanup bound.
It is not a ninety-minute end-to-end Job deadline.
The current consumer separately permits a `1800 s` stage transfer, has a configured copy-readiness wait and a Job wait bound with `+60 s`, gives the writer only `5 s` termination grace, and waits up to `120 s` for writer deletion.
Its collector has a `15 min` overall context including up to `10 min` pod readiness, plus a separate `30 s` collector cleanup context.
The source's internal stop must precede any outer Job deadline, leaving explicit room for cooperative cancellation, exact-backend terminal confirmation, terminal receipt persistence, collection and cleanup.
Connection opening is inside the observation duration; staging/build/transfer and outer readiness are not.
The concrete render must allocate these intervals and any bounded escalation within the approved host lifetime; this source supplies no outer numeric guarantee.

Before runtime, the consumer still needs an independently reviewed observation dispatcher/typed protocol, finite attempt/termination handling, exact-backend confirmation using only the existing scratch login, collection-failure/pod-loss controls, retained identity receipts and actual render/host-fit assessment.
Collection failure must retain the claim and retry collection, never observation execution.
No database/copy read, cloud upload, restore, native Job, private export, delivery push, merge, deployment or deletion is authorized by this preparation.

The full required-case enumeration, other arm/filter references and contention, negative-control depth ladders and the separate four-hour diagnostic remain unmeasured obligations.
Do not extrapolate one reference unit into all reference costs without an explicit model.
Historical psql times and summed query deadlines remain non-qualifying.
