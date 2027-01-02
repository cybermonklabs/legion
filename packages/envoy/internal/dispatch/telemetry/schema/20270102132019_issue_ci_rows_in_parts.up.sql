-- The CI refresh in bounded parts. The CI refresh (events.issue_ci_rows_refresh) took the
-- oldest stale issues, at most 250, whatever their CI, and its memory grows with the CI rows of those issues. A
-- batch with issues of many pull requests, heads, attempts or matrix jobs passed the 4,000,000,000
-- bytes (3.73 GiB) that its definer, legion_schema, may use for one query: the run failed with Code
-- 241 (memory limit exceeded), stored nothing and kept its mark, so every later run took the same
-- batch and failed again, and no issue's CI row was stored again.
--
-- A budget of CI rows. Each stale issue of the batch (at most 250) weighs its CI rows as a merge leaves
-- them (of a job or a run attempt, its newest row) in events.ci_jobs_by_head and events.ci_runs_by_head on
-- the heads of its credited pull requests (events.issue_ci_part_inputs_of).
-- A run takes the issues, in the order of their first stale change, whose weights sum to at most
-- run_budget rows; an issue heavier than run_budget adds nothing and passes to the parts refresh.
--
-- Parts. The parts refresh (events.issue_ci_parts_refresh, every 30 seconds) takes the first stale
-- issue heavier than run_budget, splits its heads into parts by cityHash64(repo, head_sha) % part
-- count (a head is never split), and computes one part with CI rows a run, at most run_budget rows,
-- into events.issue_ci_parts: the summary's own GROUP BY with the part as a key, each distinct count
-- as its aggregate state (uniqExactIfState, so a job, run or runner on heads of two parts counts once
-- when the states merge), and each group's intervals as their union. Each part carries the
-- fingerprint of its inputs, read as a merge leaves them, so a background merge does not change it.
-- A part is stale where its inputs now are not those it was computed from, or its earliest due time
-- has passed. The parts refresh computes first the parts not computed since the issue's change, and
-- stays on the issue only while more than one of those is left, so an issue whose CI keeps changing
-- does not hold it; each minute the CI due refresh (events.timeline_changes_ci_due) marks changed each
-- issue whose parts are stale while it still weighs more than run_budget, and the parts refresh takes
-- it again. A part of one head heavier than
-- run_budget is never computed: its issue stays 'parts missing', or 'parts stale' where the head grew
-- after its part was computed, and is never ready to publish. The parts refresh is created EMPTY: its
-- first run comes at its next 30-second boundary, not at the CREATE.
--
-- One publish. The CI refresh publishes an issue, alone in its run, once every part is done for the
-- inputs it has now, no part's earliest due has passed, and its weight is at most the publish ceiling
-- (events.issue_ci_parts_state, state 'ready to publish'): the summary's own outer SELECT and sweep over
-- the merged states and unions (events.issue_ci_published_of). Before that the issue has no new CI row,
-- so it reads as not covered; above the ceiling it stays so, and events.issue_ci_parts_state names it
-- 'above publish ceiling'. A published row carries its parts' parts_at, and the issue is 'published'
-- only while its newest CI row is that row: a row the CI refresh computed in a batch, while the issue
-- was lighter (a pull request's credit taken back, say), leaves it to be published again.
-- A published issue that changes outside its CI (its parts' inputs unchanged, its row's ci_due ahead)
-- gets its stored row again, computed now, in the CI run that passes it, so it reads as covered.
--
-- ci_claims holds the union of the issue's claims, cut from the sweep the summary already sorts (at
-- equal times a start sorts before an end, so touching claims join). Its one reader, the segment
-- refresh (events.visit_segment_rows_refresh), tests only whether some claim is open, so the union
-- cuts each visit as the raw claims did; but that refresh has its own limit of 1,000,000,000 bytes,
-- and on an issue's raw claims it passed half of it from 0.8 million claims and failed with Code 241
-- from 1.6 million (7.38 million on the oversized issue measured below). A row stored before this
-- migration keeps its raw claims until its issue is computed again, or until the one-time rewrite in
-- REFERENCE.md stores their union in their place.
--
-- Both refreshes run with parallel_distributed_insert_select = 0: at 1, or at its ClickHouse 26.8
-- default (2), their INSERT ... SELECT fails at analysis before it reads a row, since that path
-- evaluates the plan argument of the view in its FROM without the query's WITH clause (Code 46 in the
-- refresh, Code 47 in a plain INSERT). At 0 each runs on an empty store in about 50 MB. The store has
-- no Distributed table and reads no parallel replicas, so 0 gives nothing up.
--
-- Each refresh computes its plan (the issues it takes, the parts it computes, the issue it publishes
-- or touches, and its mark) in one scalar subquery, from one read of events.issue_ci_part_inputs_of at
-- 2^20 fine parts (cityHash64 % 1048576): each power of two up to 2^20 divides 2^20, so a part of n
-- parts is the fine parts with part % n, its weight their sum and its fingerprint the XOR of their
-- head hashes and the sums of their other counts. ClickHouse analyses an alias again at each read of
-- it in a FROM clause or a subquery, so a chain of scalar subqueries that read each other was
-- analysed once for each path through it: on an empty test store the parts refresh's query took
-- 29.7 s of analysis and its ALTER 11 to 14 s, and with one plan 5 to 7 s and 2.0 s.
--
-- Measured on a local store at ClickHouse 26.8.34.13 with the definer's limit (4,000,000,000 bytes) and
-- max_threads = 2, with synthetic data (401 issues, 6.26 million jobs, 0.30 million run attempts), each peak
-- the memory_usage of the refresh's own insert in system.query_log. The refresh before this migration failed
-- with Code 241 at 3.73 GiB on every attempt. Budgeted runs took 0.82 and 1.34 GB, part runs 1.03 to 1.08 GB,
-- and the publish of an issue at the ceiling (5,000,000 CI rows) 1.51 GB in 23.0 s.

CREATE OR REPLACE VIEW events.pull_request_heads_part_of
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM (
SELECT project, issue_key, repo, number, moves[k].2 AS head_sha, moves[k].1 AS from_at,
    if(k < length(moves), toNullable(moves[k + 1].1), NULL) AS to_at
FROM (
    SELECT project, issue_key, repo, number,
        arrayFilter((x, i) -> i = 1 OR x.2 != heads[i - 1].2, heads, arrayEnumerate(heads)) AS moves
    FROM (
        SELECT c.project AS project, c.issue_key AS issue_key, d.repository AS repo, d.number AS number,
            arraySort(x -> (x.1, x.2), groupArray((d.received_at, d.head_sha))) AS heads
        FROM (
            SELECT repository, number, fact_key, head_sha, CAST(min(received_at) AS DateTime64(3, 'UTC')) AS received_at
            FROM events.pull_request_head_events
            WHERE head_sha != '' AND (repository, number) IN (
                SELECT repo, number FROM events.pull_request_credits
                WHERE (project, issue_key) IN {issues:Array(Tuple(String, String))}
            )
            GROUP BY repository, number, fact_key, head_sha
        ) AS d
        INNER JOIN (
            SELECT project, issue_key, repo, number FROM events.pull_request_credits
            WHERE (project, issue_key) IN {issues:Array(Tuple(String, String))}
        ) AS c ON c.repo = d.repository AND c.number = d.number
        GROUP BY project, issue_key, repo, number
    )
)
ARRAY JOIN arrayEnumerate(moves) AS k
)
WHERE has({parts:Array(UInt64)}, cityHash64(toString(repo), head_sha) % {part_count:UInt64});

-- The part views below read the heads of a part as a set (each head of a pull request credited to one of
-- the issues given, in one of the parts given) from the head events themselves, as events.issue_ci_part_inputs_of
-- does, not from events.pull_request_heads_part_of: they need no head's moves, and the server analyses a
-- view again at each read of it. On a test store this took the subqueries analysed for the CI refresh's
-- query from 631 to 470, and for the parts refresh's from 477 to 334.
CREATE OR REPLACE VIEW events.issue_ci_run_attempts_part_of
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT repo, head_sha, run_id, run_attempt, best.1 AS name, best.2 AS status, best.3 AS conclusion,
    best.4 AS run_started_at, best.5 AS updated_at, best.6 AS created_at, best.7 AS received_at, best.8 AS action_rank
FROM (
    SELECT repo, head_sha, run_id, run_attempt, argMax(best, (best.8, best.7)) AS best
    FROM (
        SELECT repo, head_sha, run_id, unknown_start, best,
            if(attempt = 0 AND unknown_start IS NOT NULL AND length(matches) = 1, matches[1], attempt) AS run_attempt
        FROM (
            SELECT *, arrayMap(x -> x.1, arrayFilter(x -> has(x.2, unknown_start),
                groupArrayIf((attempt, starts), attempt != 0) OVER (PARTITION BY repo, head_sha, run_id))) AS matches
            FROM (
                SELECT repository AS repo, head_sha, run_id, run_attempt AS attempt,
                    if(run_attempt = 0, run_started_at, NULL) AS unknown_start,
                    groupUniqArray(run_started_at) AS starts,
                    argMax((name, status, conclusion, run_started_at, updated_at, created_at, received_at, action_rank),
                        (action_rank, received_at)) AS best
                FROM events.ci_runs_by_head
                WHERE (repository, head_sha) IN (
                    SELECT repository, head_sha FROM events.pull_request_head_events
                    WHERE head_sha != '' AND has({parts:Array(UInt64)}, cityHash64(toString(repository), head_sha) % {part_count:UInt64})
                        AND (repository, number) IN (
                            SELECT repo, number FROM events.pull_request_credits WHERE (project, issue_key) IN {issues:Array(Tuple(String, String))})
                )
                GROUP BY repository, head_sha, run_id, run_attempt, unknown_start
            )
        )
    )
    GROUP BY repo, head_sha, run_id, run_attempt, if(run_attempt = 0, unknown_start, NULL)
);

CREATE OR REPLACE VIEW events.issue_ci_jobs_part_of
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH now64(3, 'UTC') AS as_of
SELECT project, issue_key, repo, number, g.head_sha AS head_sha, job_id, best.1 AS run_id,
    if(best.2 = 0, NULL, toNullable(best.2)) AS run_attempt,
    best.3 AS name, best.4 AS status, best.5 AS conclusion,
    best.6 AS queued_at, best.7 AS started_at, best.8 AS completed_at,
    toUInt8(ifNull(m.marker_order > (best.10, best.9) OR m.unknown_at > best.9, false)) AS superseded,
    toUInt8(NOT did_not_run AND (best.4 != 'completed' OR best.8 IS NULL)) AS is_open,
    -- GitHub gives a job cancelled in the queue, or failed before a runner took
    -- it, a start time equal to its creation time; only the absent runner shows
    -- that it never ran.
    toUInt8(ifNull(best.4 = 'completed' AND (best.5 = 'skipped'
        OR (best.5 IN ('cancelled', 'failure') AND best.11 = '')
        OR (best.5 = 'cancelled' AND (best.7 IS NULL OR best.8 < best.7))), false)) AS did_not_run,
    toUInt8(ifNull(NOT is_open AND NOT did_not_run AND best.7 IS NOT NULL AND best.8 IS NOT NULL AND best.8 < best.7, false)) AS invalid_run,
    multiIf(is_open, NULL,
        did_not_run, if(best.5 != 'skipped' AND best.6 IS NOT NULL AND best.8 IS NOT NULL AND best.8 >= best.6,
            dateDiff('millisecond', best.6, best.8) / 1000, NULL),
        best.6 IS NOT NULL AND best.7 IS NOT NULL AND best.7 >= best.6,
            dateDiff('millisecond', best.6, best.7) / 1000, NULL) AS observed_queue_seconds,
    multiIf(did_not_run, toNullable(toFloat64(0)),
        NOT is_open AND NOT invalid_run AND best.7 IS NOT NULL AND best.8 IS NOT NULL AND best.8 >= best.7,
            toNullable(dateDiff('millisecond', best.7, best.8) / 1000), NULL) AS observed_run_seconds,
    if(is_open, if(best.4 IN ('queued', 'waiting', 'requested', 'pending'), best.6, ifNull(best.7, best.6)), NULL) AS open_start,
    multiIf(NOT is_open, '',
        best.4 = 'completed' OR m.marker_order.1 = 4 OR p.parent_status = 'completed'
            OR (best.1 != 0 AND open_start IS NOT NULL AND rm.completed_at >= open_start)
            OR (open_start IS NOT NULL AND as_of >= open_start + INTERVAL 6 HOUR), 'end_missing',
        superseded, 'unknown',
        p.parent_status IN ('queued', 'waiting', 'requested', 'pending', 'in_progress'), 'still_running',
        'unknown') AS open_state
FROM (
    SELECT h.project AS project, h.issue_key AS issue_key, h.repo AS repo, h.number AS number,
        h.head_sha AS head_sha, j.job_id AS job_id,
        argMax((j.run_id, j.run_attempt, j.name, j.status, j.conclusion, j.created_at, j.started_at, j.completed_at, j.received_at, j.action_rank, j.runner_name),
            (j.action_rank, j.received_at)) AS best
    FROM events.ci_jobs_by_head AS j
    INNER JOIN (
        SELECT DISTINCT c.project AS project, c.issue_key AS issue_key, d.repository AS repo, d.number AS number, d.head_sha AS head_sha
        FROM events.pull_request_head_events AS d
        INNER JOIN (
            SELECT project, issue_key, repo, number FROM events.pull_request_credits
            WHERE (project, issue_key) IN {issues:Array(Tuple(String, String))}
        ) AS c ON c.repo = d.repository AND c.number = d.number
        WHERE d.head_sha != '' AND has({parts:Array(UInt64)}, cityHash64(toString(d.repository), d.head_sha) % {part_count:UInt64})
            AND (d.repository, d.number) IN (
                SELECT repo, number FROM events.pull_request_credits WHERE (project, issue_key) IN {issues:Array(Tuple(String, String))})
    ) AS h ON h.repo = j.repository AND h.head_sha = j.head_sha
    WHERE (j.repository, j.head_sha) IN (
        SELECT repository, head_sha FROM events.pull_request_head_events
        WHERE head_sha != '' AND has({parts:Array(UInt64)}, cityHash64(toString(repository), head_sha) % {part_count:UInt64})
            AND (repository, number) IN (
                SELECT repo, number FROM events.pull_request_credits WHERE (project, issue_key) IN {issues:Array(Tuple(String, String))})
    )
    GROUP BY project, issue_key, repo, number, head_sha, job_id
) AS g
LEFT JOIN (
    SELECT repository, object_id,
        max((toUInt8(multiIf(action = 'queued', 1, action = 'waiting', 2, action = 'in_progress', 3, action = 'completed', 4, 0)), received_at)) AS marker_order,
        maxIf(received_at, action NOT IN ('queued', 'waiting', 'in_progress', 'completed')) AS unknown_at
    FROM events.ci_markers WHERE event = 'workflow_job' AND repository IN (
        SELECT repo FROM events.pull_request_credits
        WHERE (project, issue_key) IN {issues:Array(Tuple(String, String))}
    )
    GROUP BY repository, object_id
) AS m ON m.repository = g.repo AND m.object_id = g.job_id
-- A job's parent is its own numbered attempt: an absent number on either side matches none.
LEFT JOIN (
    SELECT repo AS repository, head_sha, run_id, run_attempt, status AS parent_status
    FROM events.issue_ci_run_attempts_part_of(issues = {issues:Array(Tuple(String, String))}, parts = {parts:Array(UInt64)}, part_count = {part_count:UInt64})
    WHERE run_attempt != 0
) AS p ON p.repository = g.repo AND p.head_sha = g.head_sha AND p.run_id = best.1 AND p.run_attempt = best.2
LEFT JOIN (
    SELECT repository, object_id, maxIf(received_at, action = 'completed') AS completed_at
    FROM events.ci_markers WHERE event = 'workflow_run' AND repository IN (
        SELECT repo FROM events.pull_request_credits
        WHERE (project, issue_key) IN {issues:Array(Tuple(String, String))}
    )
    GROUP BY repository, object_id
) AS rm ON rm.repository = g.repo AND rm.object_id = best.1;

CREATE OR REPLACE VIEW events.issue_ci_runs_part_of
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT h.project AS project, h.issue_key AS issue_key, h.repo AS repo, h.number AS number,
    h.head_sha AS head_sha, a.run_id AS run_id,
    if(a.run_attempt = 0, NULL, toNullable(a.run_attempt)) AS run_attempt,
    a.name AS name, a.status AS status, a.conclusion AS conclusion,
    if(a.run_attempt = 1, a.created_at, NULL) AS queued_at, a.run_started_at AS started_at,
    if(a.status = 'completed', a.updated_at, NULL) AS completed_at,
    toUInt8(ifNull(
        (a.action_rank < 3 AND m.completed_at >= ifNull(a.run_started_at, a.received_at)) OR (a.action_rank = 3 AND m.completed_at > a.received_at)
        OR (a.action_rank < 2 AND m.in_progress_at >= ifNull(a.run_started_at, a.received_at)) OR (a.action_rank = 2 AND m.in_progress_at > a.received_at)
        OR (a.action_rank < 1 AND m.requested_at >= ifNull(a.run_started_at, a.received_at)) OR (a.action_rank = 1 AND m.requested_at > a.received_at)
        OR m.unknown_at > a.received_at, false)) AS superseded,
    if(a.status = 'completed' AND a.run_started_at IS NOT NULL AND a.updated_at IS NOT NULL AND a.updated_at >= a.run_started_at,
        dateDiff('millisecond', a.run_started_at, a.updated_at) / 1000, NULL) AS observed_elapsed_seconds
FROM events.issue_ci_run_attempts_part_of(issues = {issues:Array(Tuple(String, String))}, parts = {parts:Array(UInt64)}, part_count = {part_count:UInt64}) AS a
INNER JOIN (
    SELECT DISTINCT c.project AS project, c.issue_key AS issue_key, d.repository AS repo, d.number AS number, d.head_sha AS head_sha
    FROM events.pull_request_head_events AS d
    INNER JOIN (
        SELECT project, issue_key, repo, number FROM events.pull_request_credits
        WHERE (project, issue_key) IN {issues:Array(Tuple(String, String))}
    ) AS c ON c.repo = d.repository AND c.number = d.number
    WHERE d.head_sha != '' AND has({parts:Array(UInt64)}, cityHash64(toString(d.repository), d.head_sha) % {part_count:UInt64})
        AND (d.repository, d.number) IN (
            SELECT repo, number FROM events.pull_request_credits WHERE (project, issue_key) IN {issues:Array(Tuple(String, String))})
) AS h ON h.repo = a.repo AND h.head_sha = a.head_sha
LEFT JOIN (
    SELECT repository, object_id,
        maxIf(received_at, action = 'completed') AS completed_at,
        maxIf(received_at, action = 'in_progress') AS in_progress_at,
        maxIf(received_at, action = 'requested') AS requested_at,
        maxIf(received_at, action NOT IN ('completed', 'in_progress', 'requested')) AS unknown_at
    FROM events.ci_markers WHERE event = 'workflow_run' AND repository IN (
        SELECT repo FROM events.pull_request_credits
        WHERE (project, issue_key) IN {issues:Array(Tuple(String, String))}
    )
    GROUP BY repository, object_id
) AS m ON m.repository = a.repo AND m.object_id = a.run_id;

CREATE OR REPLACE VIEW events.pull_request_heads_of
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.pull_request_heads_part_of(issues = {issues:Array(Tuple(String, String))}, parts = [0], part_count = 1);

CREATE OR REPLACE VIEW events.issue_ci_run_attempts_of
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_ci_run_attempts_part_of(issues = {issues:Array(Tuple(String, String))}, parts = [0], part_count = 1);

CREATE OR REPLACE VIEW events.issue_ci_jobs_of
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_ci_jobs_part_of(issues = {issues:Array(Tuple(String, String))}, parts = [0], part_count = 1);

CREATE OR REPLACE VIEW events.issue_ci_runs_of
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_ci_runs_part_of(issues = {issues:Array(Tuple(String, String))}, parts = [0], part_count = 1);

-- Beside events.issue_ci_summary's columns: ci_due, the earliest moment an open job or run of the
-- group moves to end_missing by the clock alone, NULL where none does; and ci_claims, the union of the
-- intervals the summary unions (a closed job's queue and execution, a completed jobless workflow
-- attempt), in time order, no two touching, which cut a stage visit's time (events.stage_visit_segments).
-- It reads the part views at one part, as events.issue_ci_jobs_of and events.issue_ci_runs_of do, one
-- view fewer for the server to analyse.
CREATE OR REPLACE VIEW events.issue_ci_summary_of
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, repo, number, job_count, run_only_count, private_repo_count,
    open_count, still_running_count, end_missing_count, unknown_open_count, open_since, did_not_run_count, invalid_run_count,
    if(empty(queues), if(no_run_queue_missing = 0 AND closed_job_count = 0 AND closed_run_only_count = 0, toNullable(toFloat64(0)), NULL), toNullable(queue_ms / 1000)) AS observed_queue_seconds,
    if(empty(runs), if(closed_job_count = 0 AND closed_run_only_count = 0, toNullable(toFloat64(0)), NULL), toNullable(run_ms / 1000)) AS observed_run_seconds,
    if(run_only_count = 0 OR closed_run_only_count = 0, toNullable(toFloat64(0)), if(empty(unsplit), NULL, toNullable(unsplit_ms / 1000))) AS observed_unsplit_seconds,
    if(unsplit_missing_count > 0 OR queue_ms + run_ms + unsplit_ms = 0, NULL,
        toNullable(unsplit_ms / (queue_ms + run_ms + unsplit_ms))) AS unsplit_share,
    queue_missing_count, run_missing_count, unsplit_missing_count,
    ci_due, arrayZip(
        arrayFilter((t, d, p) -> d > 0 AND p = 0, arrayMap(b -> b.1, boundaries), claim_depth, arrayPopBack(arrayPushFront(claim_depth, 0))),
        arrayFilter((t, d) -> d = 0, arrayMap(b -> b.1, boundaries), claim_depth)) AS ci_claims
FROM (
    SELECT *,
        arraySort(x -> (x.1, -(x.2 + x.3 + x.4)), arrayConcat(
            arrayMap(x -> (x.1, toInt64(1), toInt64(0), toInt64(0)), queues),
            arrayMap(x -> (x.2, toInt64(-1), toInt64(0), toInt64(0)), queues),
            arrayMap(x -> (x.1, toInt64(0), toInt64(1), toInt64(0)), runs),
            arrayMap(x -> (x.2, toInt64(0), toInt64(-1), toInt64(0)), runs),
            arrayMap(x -> (x.1, toInt64(0), toInt64(0), toInt64(1)), unsplit),
            arrayMap(x -> (x.2, toInt64(0), toInt64(0), toInt64(-1)), unsplit))) AS boundaries,
        arrayCumSum(arrayMap(x -> x.2, boundaries)) AS queue_depth,
        arrayCumSum(arrayMap(x -> x.3, boundaries)) AS run_depth,
        arrayCumSum(arrayMap(x -> x.4, boundaries)) AS unsplit_depth,
        arrayMap((q, r, u) -> q + r + u, queue_depth, run_depth, unsplit_depth) AS claim_depth,
        arraySum(arrayMap(i -> if(queue_depth[i] > 0 AND run_depth[i] = 0 AND unsplit_depth[i] = 0,
            dateDiff('millisecond', boundaries[i].1, boundaries[i + 1].1), 0),
            arrayEnumerate(arrayPopBack(boundaries)))) AS queue_ms,
        arraySum(arrayMap(i -> if(run_depth[i] > 0,
            dateDiff('millisecond', boundaries[i].1, boundaries[i + 1].1), 0),
            arrayEnumerate(arrayPopBack(boundaries)))) AS run_ms,
        arraySum(arrayMap(i -> if(unsplit_depth[i] > 0 AND run_depth[i] = 0,
            dateDiff('millisecond', boundaries[i].1, boundaries[i + 1].1), 0),
            arrayEnumerate(arrayPopBack(boundaries)))) AS unsplit_ms
    FROM (
        SELECT project, issue_key, repo, number,
            uniqExactIf((repo, object_id), observation = 'job') AS job_count,
            uniqExactIf((repo, object_id, attempt, unknown_start), observation = 'run') AS run_only_count,
            uniqExactIf((repo, object_id), observation = 'job' AND NOT is_open AND NOT did_not_run) AS closed_job_count,
            uniqExactIf((repo, object_id, attempt, unknown_start), observation = 'run' AND status = 'completed' AND completed_at IS NOT NULL) AS closed_run_only_count,
            uniqExactIf((repo, observation, object_id, attempt, unknown_start), is_open) AS open_count,
            uniqExactIf((repo, observation, object_id, attempt, unknown_start), is_open AND open_state = 'still_running') AS still_running_count,
            uniqExactIf((repo, observation, object_id, attempt, unknown_start), is_open AND open_state = 'end_missing') AS end_missing_count,
            uniqExactIf((repo, observation, object_id, attempt, unknown_start), is_open AND open_state = 'unknown') AS unknown_open_count,
            uniqExactIf((repo, object_id), observation = 'job' AND did_not_run) AS did_not_run_count,
            uniqExactIf((repo, object_id), observation = 'job' AND invalid_run) AS invalid_run_count,
            if(countIf(is_open AND open_start IS NOT NULL) = 0, NULL,
                minIf(open_start, is_open AND open_start IS NOT NULL)) AS open_since,
            if(countIf(due IS NOT NULL) = 0, NULL, minIf(due, due IS NOT NULL)) AS ci_due,
            uniqExactIf(repo, repo IN (SELECT repository FROM events.private_repositories)) AS private_repo_count,
            uniqExactIf((repo, observation, object_id, attempt, unknown_start), (observation = 'run' AND NOT is_open) OR (observation = 'job' AND NOT is_open AND (NOT did_not_run OR conclusion != 'skipped') AND NOT queue_valid)) AS queue_missing_count,
            countIf(observation = 'job' AND NOT is_open AND did_not_run AND conclusion != 'skipped' AND NOT queue_valid) AS no_run_queue_missing,
            uniqExactIf((repo, observation, object_id, attempt, unknown_start), (observation = 'run' AND NOT is_open) OR (observation = 'job' AND NOT is_open AND NOT did_not_run AND NOT invalid_run AND NOT run_valid)) AS run_missing_count,
            uniqExactIf((repo, object_id, attempt, unknown_start), observation = 'run' AND NOT is_open AND NOT unsplit_valid) AS unsplit_missing_count,
            groupArrayIf((assumeNotNull(queued_at), assumeNotNull(queue_end)), queue_valid) AS queues,
            groupArrayIf((assumeNotNull(started_at), assumeNotNull(run_end)), run_valid) AS runs,
            groupArrayIf((assumeNotNull(unsplit_start), assumeNotNull(unsplit_end)), unsplit_valid) AS unsplit
        FROM (
            SELECT *,
                ifNull(started_at, queued_at) AS unsplit_start,
                -- When an open observation's state moves to end_missing by the clock alone (a job 6 hours
                -- after its open start, a run 35 days after), as events.issue_ci_jobs and the run part below
                -- read now; NULL where nothing moves by the clock.
                if(is_open AND open_state != 'end_missing' AND open_start IS NOT NULL,
                    toNullable(if(observation = 'job', assumeNotNull(open_start) + INTERVAL 6 HOUR, assumeNotNull(open_start) + INTERVAL 35 DAY)), NULL) AS due,
                if(observation = 'job' AND NOT is_open, if(did_not_run, no_run_queue_end, started_at), NULL) AS queue_end,
                if(observation = 'job' AND NOT is_open AND NOT did_not_run, completed_at, NULL) AS run_end,
                if(observation = 'run' AND status = 'completed', completed_at, NULL) AS unsplit_end,
                ifNull(observation = 'job' AND queued_at IS NOT NULL AND queue_end IS NOT NULL AND queue_end >= queued_at, false) AS queue_valid,
                ifNull(observation = 'job' AND started_at IS NOT NULL AND run_end IS NOT NULL AND run_end >= started_at, false) AS run_valid,
                ifNull(observation = 'run' AND unsplit_start IS NOT NULL AND unsplit_end IS NOT NULL AND unsplit_end >= unsplit_start, false) AS unsplit_valid
            FROM (
                SELECT * EXCEPT (job_attempts) FROM (
                    SELECT *, groupUniqArrayIf(attempt, observation = 'job') OVER (
                        PARTITION BY project, issue_key, repo, number, run_id
                    ) AS job_attempts
                    FROM (
                        SELECT project, issue_key, repo, number, 'job' AS observation, job_id AS object_id, run_id,
                            ifNull(run_attempt, toUInt32(0)) AS attempt, status, queued_at, started_at, completed_at, superseded,
                            is_open, did_not_run, invalid_run, open_start, open_state, conclusion,
                            if(did_not_run AND conclusion != 'skipped', completed_at, NULL) AS no_run_queue_end,
                            CAST(NULL AS Nullable(DateTime64(3, 'UTC'))) AS unknown_start
                        FROM events.issue_ci_jobs_part_of(issues = {issues:Array(Tuple(String, String))}, parts = [0], part_count = 1)
                        UNION ALL
                        SELECT project, issue_key, repo, number, 'run', run_id, run_id,
                            ifNull(run_attempt, toUInt32(0)), status, queued_at, started_at, completed_at, superseded,
                            toUInt8(completed_at IS NULL) AS is_open, toUInt8(0), toUInt8(0),
                            if(is_open, ifNull(started_at, queued_at), NULL) AS open_start,
                            multiIf(NOT is_open, '',
                                status = 'completed' OR (open_start IS NOT NULL AND now64(3, 'UTC') >= open_start + INTERVAL 35 DAY), 'end_missing',
                                superseded, 'unknown',
                                status IN ('queued', 'waiting', 'requested', 'pending', 'in_progress'), 'still_running',
                                'unknown') AS open_state, conclusion,
                            CAST(NULL AS Nullable(DateTime64(3, 'UTC'))),
                            if(run_attempt IS NULL, started_at, NULL)
                        FROM events.issue_ci_runs_part_of(issues = {issues:Array(Tuple(String, String))}, parts = [0], part_count = 1)
                    )
                ) WHERE observation = 'job' OR empty(job_attempts)
                    OR (attempt != 0 AND NOT has(job_attempts, attempt) AND NOT has(job_attempts, 0))
            )
        )
        GROUP BY GROUPING SETS ((project, issue_key, repo, number), (project, issue_key))
    )
);

CREATE OR REPLACE VIEW events.issue_ci_observations_part_of
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * EXCEPT (job_attempts) FROM (
    SELECT *, groupUniqArrayIf(attempt, observation = 'job') OVER (
        PARTITION BY project, issue_key, repo, number, run_id
    ) AS job_attempts
    FROM (
        SELECT project, issue_key, repo, number, head_sha, 'job' AS observation, job_id AS object_id, run_id,
            ifNull(run_attempt, toUInt32(0)) AS attempt, status, queued_at, started_at, completed_at, superseded,
            is_open, did_not_run, invalid_run, open_start, open_state, conclusion,
            if(did_not_run AND conclusion != 'skipped', completed_at, NULL) AS no_run_queue_end,
            CAST(NULL AS Nullable(DateTime64(3, 'UTC'))) AS unknown_start
        FROM events.issue_ci_jobs_part_of(issues = {issues:Array(Tuple(String, String))}, parts = {parts:Array(UInt64)}, part_count = {part_count:UInt64})
        UNION ALL
        SELECT project, issue_key, repo, number, head_sha, 'run', run_id, run_id,
            ifNull(run_attempt, toUInt32(0)), status, queued_at, started_at, completed_at, superseded,
            toUInt8(completed_at IS NULL) AS is_open, toUInt8(0), toUInt8(0),
            if(is_open, ifNull(started_at, queued_at), NULL) AS open_start,
            multiIf(NOT is_open, '',
                status = 'completed' OR (open_start IS NOT NULL AND now64(3, 'UTC') >= open_start + INTERVAL 35 DAY), 'end_missing',
                superseded, 'unknown',
                status IN ('queued', 'waiting', 'requested', 'pending', 'in_progress'), 'still_running',
                'unknown') AS open_state, conclusion,
            CAST(NULL AS Nullable(DateTime64(3, 'UTC'))),
            if(run_attempt IS NULL, started_at, NULL)
        FROM events.issue_ci_runs_part_of(issues = {issues:Array(Tuple(String, String))}, parts = {parts:Array(UInt64)}, part_count = {part_count:UInt64})
    )
) WHERE observation = 'job' OR empty(job_attempts)
    OR (attempt != 0 AND NOT has(job_attempts, attempt) AND NOT has(job_attempts, 0));

CREATE OR REPLACE VIEW events.issue_ci_part_sums_of
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
-- Each group's intervals as their union, which the sweep reads. At equal times an interval's start
-- sorts before another's end.
SELECT * EXCEPT (queues, runs, unsplit, queues_ends, runs_ends, unsplit_ends, queues_depth, runs_depth, unsplit_depth),
    arrayZip(
        arrayFilter((t, d, p) -> d > 0 AND p = 0, arrayMap(e -> e.1, queues_ends), queues_depth, arrayPopBack(arrayPushFront(queues_depth, 0))),
        arrayFilter((t, d) -> d = 0, arrayMap(e -> e.1, queues_ends), queues_depth)) AS queue_union,
    arrayZip(
        arrayFilter((t, d, p) -> d > 0 AND p = 0, arrayMap(e -> e.1, runs_ends), runs_depth, arrayPopBack(arrayPushFront(runs_depth, 0))),
        arrayFilter((t, d) -> d = 0, arrayMap(e -> e.1, runs_ends), runs_depth)) AS run_union,
    arrayZip(
        arrayFilter((t, d, p) -> d > 0 AND p = 0, arrayMap(e -> e.1, unsplit_ends), unsplit_depth, arrayPopBack(arrayPushFront(unsplit_depth, 0))),
        arrayFilter((t, d) -> d = 0, arrayMap(e -> e.1, unsplit_ends), unsplit_depth)) AS unsplit_union
FROM (
    SELECT *,
        arraySort(e -> (e.1, -e.2), arrayConcat(arrayMap(x -> (x.1, toInt64(1)), queues), arrayMap(x -> (x.2, toInt64(-1)), queues))) AS queues_ends,
        arrayCumSum(arrayMap(e -> e.2, queues_ends)) AS queues_depth,
        arraySort(e -> (e.1, -e.2), arrayConcat(arrayMap(x -> (x.1, toInt64(1)), runs), arrayMap(x -> (x.2, toInt64(-1)), runs))) AS runs_ends,
        arrayCumSum(arrayMap(e -> e.2, runs_ends)) AS runs_depth,
        arraySort(e -> (e.1, -e.2), arrayConcat(arrayMap(x -> (x.1, toInt64(1)), unsplit), arrayMap(x -> (x.2, toInt64(-1)), unsplit))) AS unsplit_ends,
        arrayCumSum(arrayMap(e -> e.2, unsplit_ends)) AS unsplit_depth
    FROM (
    SELECT project, issue_key, part, repo, number,
        uniqExactIfState((repo, object_id), observation = 'job') AS job_count,
        uniqExactIfState((repo, object_id, attempt, unknown_start), observation = 'run') AS run_only_count,
        uniqExactIfState((repo, object_id), observation = 'job' AND NOT is_open AND NOT did_not_run) AS closed_job_count,
        uniqExactIfState((repo, object_id, attempt, unknown_start), observation = 'run' AND status = 'completed' AND completed_at IS NOT NULL) AS closed_run_only_count,
        uniqExactIfState((repo, observation, object_id, attempt, unknown_start), is_open) AS open_count,
        uniqExactIfState((repo, observation, object_id, attempt, unknown_start), is_open AND open_state = 'still_running') AS still_running_count,
        uniqExactIfState((repo, observation, object_id, attempt, unknown_start), is_open AND open_state = 'end_missing') AS end_missing_count,
        uniqExactIfState((repo, observation, object_id, attempt, unknown_start), is_open AND open_state = 'unknown') AS unknown_open_count,
        uniqExactIfState((repo, object_id), observation = 'job' AND did_not_run) AS did_not_run_count,
        uniqExactIfState((repo, object_id), observation = 'job' AND invalid_run) AS invalid_run_count,
        if(countIf(is_open AND open_start IS NOT NULL) = 0, NULL,
            minIf(open_start, is_open AND open_start IS NOT NULL)) AS open_since,
        if(countIf(due IS NOT NULL) = 0, NULL, minIf(due, due IS NOT NULL)) AS ci_due,
        uniqExactIfState(repo, repo IN (SELECT repository FROM events.private_repositories)) AS private_repo_count,
        uniqExactIfState((repo, observation, object_id, attempt, unknown_start), (observation = 'run' AND NOT is_open) OR (observation = 'job' AND NOT is_open AND (NOT did_not_run OR conclusion != 'skipped') AND NOT queue_valid)) AS queue_missing_count,
        countIf(observation = 'job' AND NOT is_open AND did_not_run AND conclusion != 'skipped' AND NOT queue_valid) AS no_run_queue_missing,
        uniqExactIfState((repo, observation, object_id, attempt, unknown_start), (observation = 'run' AND NOT is_open) OR (observation = 'job' AND NOT is_open AND NOT did_not_run AND NOT invalid_run AND NOT run_valid)) AS run_missing_count,
        uniqExactIfState((repo, object_id, attempt, unknown_start), observation = 'run' AND NOT is_open AND NOT unsplit_valid) AS unsplit_missing_count,
        groupArrayIf((assumeNotNull(queued_at), assumeNotNull(queue_end)), queue_valid) AS queues,
        groupArrayIf((assumeNotNull(started_at), assumeNotNull(run_end)), run_valid) AS runs,
        groupArrayIf((assumeNotNull(unsplit_start), assumeNotNull(unsplit_end)), unsplit_valid) AS unsplit
    FROM (
        SELECT *,
            ifNull(started_at, queued_at) AS unsplit_start,
            -- When an open observation's state moves to end_missing by the clock alone (a job 6 hours
            -- after its open start, a run 35 days after), as events.issue_ci_jobs and the run part below
            -- read now; NULL where nothing moves by the clock.
            if(is_open AND open_state != 'end_missing' AND open_start IS NOT NULL,
                toNullable(if(observation = 'job', assumeNotNull(open_start) + INTERVAL 6 HOUR, assumeNotNull(open_start) + INTERVAL 35 DAY)), NULL) AS due,
            if(observation = 'job' AND NOT is_open, if(did_not_run, no_run_queue_end, started_at), NULL) AS queue_end,
            if(observation = 'job' AND NOT is_open AND NOT did_not_run, completed_at, NULL) AS run_end,
            if(observation = 'run' AND status = 'completed', completed_at, NULL) AS unsplit_end,
            ifNull(observation = 'job' AND queued_at IS NOT NULL AND queue_end IS NOT NULL AND queue_end >= queued_at, false) AS queue_valid,
            ifNull(observation = 'job' AND started_at IS NOT NULL AND run_end IS NOT NULL AND run_end >= started_at, false) AS run_valid,
            ifNull(observation = 'run' AND unsplit_start IS NOT NULL AND unsplit_end IS NOT NULL AND unsplit_end >= unsplit_start, false) AS unsplit_valid
        FROM (
            SELECT *, cityHash64(toString(repo), head_sha) % {part_count:UInt64} AS part
            FROM events.issue_ci_observations_part_of(issues = {issues:Array(Tuple(String, String))}, parts = {parts:Array(UInt64)}, part_count = {part_count:UInt64})
        )
    )
    GROUP BY GROUPING SETS ((project, issue_key, part, repo, number), (project, issue_key, part))
    )
);

CREATE TABLE IF NOT EXISTS events.issue_ci_parts (
    project LowCardinality(String),
    issue_key String,
    part_count UInt64,
    part UInt64,
    computed_at DateTime64(3, 'UTC'),
    through Tuple(changed_at DateTime64(3, 'UTC'), project String, issue_key String),
    fingerprint Tuple(heads UInt64, head_rows UInt64, jobs UInt64, jobs_hash UInt64, runs UInt64, runs_hash UInt64,
        markers UInt64, markers_hash UInt64),
    groups UInt64,
    weight UInt64,
    due Nullable(DateTime64(3, 'UTC')),
    repo String,
    number UInt64,
    job_count AggregateFunction(uniqExactIf, Tuple(String, UInt64), UInt8),
    run_only_count AggregateFunction(uniqExactIf, Tuple(String, UInt64, UInt32, Nullable(DateTime64(3, 'UTC'))), UInt8),
    closed_job_count AggregateFunction(uniqExactIf, Tuple(String, UInt64), UInt8),
    closed_run_only_count AggregateFunction(uniqExactIf, Tuple(String, UInt64, UInt32, Nullable(DateTime64(3, 'UTC'))), UInt8),
    open_count AggregateFunction(uniqExactIf, Tuple(String, String, UInt64, UInt32, Nullable(DateTime64(3, 'UTC'))), UInt8),
    still_running_count AggregateFunction(uniqExactIf, Tuple(String, String, UInt64, UInt32, Nullable(DateTime64(3, 'UTC'))), UInt8),
    end_missing_count AggregateFunction(uniqExactIf, Tuple(String, String, UInt64, UInt32, Nullable(DateTime64(3, 'UTC'))), UInt8),
    unknown_open_count AggregateFunction(uniqExactIf, Tuple(String, String, UInt64, UInt32, Nullable(DateTime64(3, 'UTC'))), UInt8),
    did_not_run_count AggregateFunction(uniqExactIf, Tuple(String, UInt64), UInt8),
    invalid_run_count AggregateFunction(uniqExactIf, Tuple(String, UInt64), UInt8),
    private_repo_count AggregateFunction(uniqExactIf, String, UInt8),
    queue_missing_count AggregateFunction(uniqExactIf, Tuple(String, String, UInt64, UInt32, Nullable(DateTime64(3, 'UTC'))), UInt8),
    run_missing_count AggregateFunction(uniqExactIf, Tuple(String, String, UInt64, UInt32, Nullable(DateTime64(3, 'UTC'))), UInt8),
    unsplit_missing_count AggregateFunction(uniqExactIf, Tuple(String, UInt64, UInt32, Nullable(DateTime64(3, 'UTC'))), UInt8),
    no_run_queue_missing UInt64,
    open_since Nullable(DateTime64(3, 'UTC')),
    ci_due Nullable(DateTime64(3, 'UTC')),
    queue_union Array(Tuple(DateTime64(3, 'UTC'), DateTime64(3, 'UTC'))),
    run_union Array(Tuple(DateTime64(3, 'UTC'), DateTime64(3, 'UTC'))),
    unsplit_union Array(Tuple(DateTime64(3, 'UTC'), DateTime64(3, 'UTC'))),
    PROJECTION through_max (SELECT max(through))
) ENGINE = ReplicatedMergeTree
ORDER BY (project, issue_key, part_count, part, computed_at)
TTL toDateTime(computed_at) + INTERVAL 7 DAY
SETTINGS index_granularity = 256, deduplicate_merge_projection_mode = 'rebuild',
    fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

-- tuple(): argMax skips a NULL argument, and the newest computation of a part has no due where no job of it
-- is open, so without it the part would keep the due of an older computation and read stale once that passed.
CREATE OR REPLACE VIEW events.issue_ci_parts_done
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, part_count, part, max(at) AS computed_at, argMax(fp, at) AS fingerprint,
    argMax(tuple(first_due), at).1 AS due, argMax(part_weight, at) AS weight
FROM (
    SELECT project, issue_key, part_count, part, computed_at AS at, any(fingerprint) AS fp, any(due) AS first_due,
        any(weight) AS part_weight
    FROM events.issue_ci_parts
    WHERE part_count > 0
    GROUP BY project, issue_key, part_count, part, at
    HAVING count() = max(groups) AND min(groups) = max(groups)
)
GROUP BY project, issue_key, part_count, part;

-- The inputs of each part of the issues given, at the part count given for each (part_counts[i] for issues[i]):
-- its weight (CI rows: jobs and run attempts) and its fingerprint. Its heads are those of events.pull_request_heads_of
-- as a set, each head of a pull request credited to the issue, read here from the head events themselves: the
-- refreshes read this view in their plans, and a read of the heads view costs the server a larger analysis.
-- Each delivery table is read FINAL, as a merge leaves it: of a job's or a run attempt's rows the one of the
-- highest action_rank, of a marker's the delivery once. So a background merge changes no part's weight or
-- fingerprint, and a new delivery changes both. A marker counts on the heads of the job or run it names: a run's
-- on the heads of its run rows and of its jobs, since a job reads its run's markers by its run id.
CREATE OR REPLACE VIEW events.issue_ci_part_inputs_of
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT h.project AS project, h.issue_key AS issue_key, h.part_count AS part_count, h.part AS part,
    sum(c.jobs + c.runs) AS weight,
    (groupBitXor(cityHash64(h.repo, h.number, h.head_sha)), count(), sum(c.jobs), sum(c.jobs_hash), sum(c.runs), sum(c.runs_hash),
        sum(c.markers), sum(c.markers_hash)) AS fingerprint
FROM (
    SELECT DISTINCT toString(c.project) AS project, c.issue_key AS issue_key, toString(d.repository) AS repo, d.number AS number,
        d.head_sha AS head_sha,
        {part_counts:Array(UInt64)}[indexOf({issues:Array(Tuple(String, String))}, (toString(c.project), c.issue_key))] AS part_count,
        cityHash64(toString(d.repository), d.head_sha) % part_count AS part
    FROM events.pull_request_head_events AS d
    INNER JOIN (
        SELECT project, issue_key, repo, number FROM events.pull_request_credits
        WHERE (project, issue_key) IN {issues:Array(Tuple(String, String))}
    ) AS c ON c.repo = d.repository AND c.number = d.number
    WHERE d.head_sha != ''
) AS h
LEFT JOIN (
    SELECT repository, head_sha, sum(jobs) AS jobs, sum(jobs_hash) AS jobs_hash, sum(runs) AS runs, sum(runs_hash) AS runs_hash,
        sum(markers) AS markers, sum(markers_hash) AS markers_hash
    FROM (
        SELECT toString(repository) AS repository, head_sha, count() AS jobs, sum(cityHash64(job_id, run_id, run_attempt, action_rank, status, received_at)) AS jobs_hash,
            toUInt64(0) AS runs, toUInt64(0) AS runs_hash, toUInt64(0) AS markers, toUInt64(0) AS markers_hash
        FROM events.ci_jobs_by_head FINAL
        WHERE (repository, head_sha) IN (
            SELECT repository, head_sha FROM events.pull_request_head_events
            WHERE head_sha != '' AND (repository, number) IN (
                SELECT repo, number FROM events.pull_request_credits WHERE (project, issue_key) IN {issues:Array(Tuple(String, String))}))
        GROUP BY repository, head_sha
        UNION ALL
        SELECT toString(repository), head_sha, 0, 0, count(), sum(cityHash64(run_id, run_attempt, action_rank, status, received_at)), 0, 0
        FROM events.ci_runs_by_head FINAL
        WHERE (repository, head_sha) IN (
            SELECT repository, head_sha FROM events.pull_request_head_events
            WHERE head_sha != '' AND (repository, number) IN (
                SELECT repo, number FROM events.pull_request_credits WHERE (project, issue_key) IN {issues:Array(Tuple(String, String))}))
        GROUP BY repository, head_sha
        UNION ALL
        SELECT o.repository, o.head_sha, 0, 0, 0, 0, count(), sum(cityHash64(m.event, m.object_id, m.action, m.received_at))
        FROM (
            -- Each head of an object with a marker: a job's, and a run's, from its run rows and its jobs' rows.
            SELECT DISTINCT repository, head_sha, event, object_id FROM (
                SELECT toString(repository) AS repository, head_sha, 'workflow_job' AS event, job_id AS object_id FROM events.ci_jobs_by_head
                WHERE (repository, head_sha) IN (
                    SELECT repository, head_sha FROM events.pull_request_head_events
                    WHERE head_sha != '' AND (repository, number) IN (
                        SELECT repo, number FROM events.pull_request_credits WHERE (project, issue_key) IN {issues:Array(Tuple(String, String))}))
                    AND (toString(repository), job_id) IN (SELECT repository, object_id FROM events.ci_markers WHERE event = 'workflow_job' AND repository IN (
                        SELECT repo FROM events.pull_request_credits WHERE (project, issue_key) IN {issues:Array(Tuple(String, String))}))
                UNION ALL
                SELECT toString(repository), head_sha, 'workflow_run', run_id FROM events.ci_jobs_by_head
                WHERE (repository, head_sha) IN (
                    SELECT repository, head_sha FROM events.pull_request_head_events
                    WHERE head_sha != '' AND (repository, number) IN (
                        SELECT repo, number FROM events.pull_request_credits WHERE (project, issue_key) IN {issues:Array(Tuple(String, String))}))
                    AND (toString(repository), run_id) IN (SELECT repository, object_id FROM events.ci_markers WHERE event = 'workflow_run' AND repository IN (
                        SELECT repo FROM events.pull_request_credits WHERE (project, issue_key) IN {issues:Array(Tuple(String, String))}))
                UNION ALL
                SELECT toString(repository), head_sha, 'workflow_run', run_id FROM events.ci_runs_by_head
                WHERE (repository, head_sha) IN (
                    SELECT repository, head_sha FROM events.pull_request_head_events
                    WHERE head_sha != '' AND (repository, number) IN (
                        SELECT repo, number FROM events.pull_request_credits WHERE (project, issue_key) IN {issues:Array(Tuple(String, String))}))
                    AND (toString(repository), run_id) IN (SELECT repository, object_id FROM events.ci_markers WHERE event = 'workflow_run' AND repository IN (
                        SELECT repo FROM events.pull_request_credits WHERE (project, issue_key) IN {issues:Array(Tuple(String, String))}))
            )
        ) AS o
        INNER JOIN (
            SELECT repository, toString(event) AS event, object_id, action, received_at FROM events.ci_markers FINAL
            WHERE event IN ('workflow_job', 'workflow_run') AND repository IN (
                SELECT repo FROM events.pull_request_credits WHERE (project, issue_key) IN {issues:Array(Tuple(String, String))})
        ) AS m ON m.repository = o.repository AND m.object_id = o.object_id AND m.event = o.event
        GROUP BY o.repository, o.head_sha
    )
    GROUP BY repository, head_sha
) AS c ON c.repository = h.repo AND c.head_sha = h.head_sha
GROUP BY project, issue_key, part_count, part;

-- The parts a publish stored the row from: their parts_at (events.issue_ci_parts_state), the newest
-- computed_at of the issue's newest parts. A row the CI refresh computed in a batch has none.
ALTER TABLE events.issue_ci_rows ADD COLUMN IF NOT EXISTS parts_at Nullable(DateTime64(3, 'UTC'))
    COMMENT 'The parts_at of the parts a publish stored this row from (events.issue_ci_parts_state), and of a row stored again from it; NULL for a row the CI refresh computed from the issue''s CI rows';

-- Each issue's newest parts, of the part count of its newest done part, and their state: 'parts missing'
-- while a part has no done computation; 'published' while its newest CI row came from these parts (the
-- row's parts_at is theirs); 'parts stale' where a part's inputs now are not those it was computed from
-- (events.issue_ci_part_inputs_of), or its earliest due has passed; 'above publish ceiling' where their
-- weight is above the ceiling; else 'ready to publish'. The inputs are read for the issues whose parts are
-- all done and not published alone. weight_now is the issue's weight in those inputs, which the CI due
-- refresh reads to leave a stale issue that now weighs at most the run budget: the CI refresh computes such
-- an issue in a batch, and no parts run takes it, so marking it changed would bring nothing back.
CREATE OR REPLACE VIEW events.issue_ci_parts_state
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH (SELECT groupArray((p.project, p.issue_key, p.part_count, p.parts_done, p.weight, p.parts_at, p.due, p.done, c.ci_computed_at,
        p.parts_done = p.part_count AND ifNull(c.parts_at = p.parts_at, false)))
    FROM (
        SELECT toString(d.project) AS project, d.issue_key AS issue_key, d.part_count AS part_count, count() AS parts_done,
            sum(d.weight) AS weight, max(d.computed_at) AS parts_at, min(d.due) AS due, groupArray((d.part, d.fingerprint, d.due)) AS done
        FROM events.issue_ci_parts_done AS d
        INNER JOIN (
            SELECT project, issue_key, argMax(part_count, computed_at) AS newest FROM events.issue_ci_parts_done GROUP BY project, issue_key
        ) AS n ON n.project = d.project AND n.issue_key = d.issue_key AND n.newest = d.part_count
        GROUP BY project, issue_key, part_count
    ) AS p
    LEFT JOIN (
        -- tuple(): argMax skips a NULL argument, and the newest row's parts_at is NULL where a batch stored it.
        SELECT toString(project) AS project, issue_key, toNullable(max(computed_at)) AS ci_computed_at, argMax(tuple(parts_at), computed_at).1 AS parts_at
        FROM events.issue_ci_rows
        WHERE (project, issue_key) IN (SELECT project, issue_key FROM events.issue_ci_parts WHERE part_count > 0)
        GROUP BY project, issue_key
    ) AS c ON c.project = p.project AND c.issue_key = p.issue_key
    ) AS newest,
    (SELECT arrayFilter(r -> r.4 = r.3 AND NOT r.10, newest)) AS unpublished,
    (SELECT arrayMap(r -> (r.1, r.2), unpublished)) AS unpublished_issues,
    (SELECT arrayMap(r -> r.3, unpublished)) AS unpublished_counts
SELECT n.project AS project, n.issue_key AS issue_key, r.3 AS part_count, r.4 AS parts_done, r.5 AS weight, toUInt64(5000000) AS publish_ceiling,
    i.weight_now AS weight_now, r.6 AS parts_at, r.9 AS ci_computed_at, r.7 AS due,
    -- A done part is stale where its inputs now (a part with no head: none) are not those it was computed from,
    -- or its earliest due has passed.
    arrayCount(d -> d.2 != arrayFirst(x -> x.1 = d.1, i.inputs_now).2 OR ifNull(d.3 <= now64(3, 'UTC'), false), r.8) AS stale_parts,
    multiIf(r.4 < r.3, 'parts missing',
        r.10, 'published',
        stale_parts > 0, 'parts stale',
        r.5 > publish_ceiling, 'above publish ceiling',
        'ready to publish') AS state
FROM (SELECT r.1 AS project, r.2 AS issue_key, r FROM (SELECT arrayJoin(newest) AS r)) AS n
LEFT JOIN (
    SELECT project, issue_key, groupArray((part, fingerprint)) AS inputs_now, sum(weight) AS weight_now
    FROM events.issue_ci_part_inputs_of(issues = unpublished_issues, part_counts = unpublished_counts)
    GROUP BY project, issue_key
) AS i ON i.project = n.project AND i.issue_key = n.issue_key;

-- An issue's row from its done parts, while it has each of its parts with each of that part's groups: the plan read
-- its parts before this read, and a part that its TTL removed between the two leaves the issue no row. The check
-- reads the grouped rows, as a check of the raw part rows before the GROUP BY held every aggregate state at once.
CREATE OR REPLACE VIEW events.issue_ci_published_of
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, repo, number, job_count, run_only_count, private_repo_count,
    open_count, still_running_count, end_missing_count, unknown_open_count, open_since, did_not_run_count, invalid_run_count,
    if(empty(queues), if(no_run_queue_missing = 0 AND closed_job_count = 0 AND closed_run_only_count = 0, toNullable(toFloat64(0)), NULL), toNullable(queue_ms / 1000)) AS observed_queue_seconds,
    if(empty(runs), if(closed_job_count = 0 AND closed_run_only_count = 0, toNullable(toFloat64(0)), NULL), toNullable(run_ms / 1000)) AS observed_run_seconds,
    if(run_only_count = 0 OR closed_run_only_count = 0, toNullable(toFloat64(0)), if(empty(unsplit), NULL, toNullable(unsplit_ms / 1000))) AS observed_unsplit_seconds,
    if(unsplit_missing_count > 0 OR queue_ms + run_ms + unsplit_ms = 0, NULL,
        toNullable(unsplit_ms / (queue_ms + run_ms + unsplit_ms))) AS unsplit_share,
    queue_missing_count, run_missing_count, unsplit_missing_count,
    ci_due, arrayZip(
        arrayFilter((t, d, p) -> d > 0 AND p = 0, arrayMap(b -> b.1, boundaries), claim_depth, arrayPopBack(arrayPushFront(claim_depth, 0))),
        arrayFilter((t, d) -> d = 0, arrayMap(b -> b.1, boundaries), claim_depth)) AS ci_claims
FROM (
    SELECT *,
        arraySort(x -> (x.1, -(x.2 + x.3 + x.4)), arrayConcat(
            arrayMap(x -> (x.1, toInt64(1), toInt64(0), toInt64(0)), queues),
            arrayMap(x -> (x.2, toInt64(-1), toInt64(0), toInt64(0)), queues),
            arrayMap(x -> (x.1, toInt64(0), toInt64(1), toInt64(0)), runs),
            arrayMap(x -> (x.2, toInt64(0), toInt64(-1), toInt64(0)), runs),
            arrayMap(x -> (x.1, toInt64(0), toInt64(0), toInt64(1)), unsplit),
            arrayMap(x -> (x.2, toInt64(0), toInt64(0), toInt64(-1)), unsplit))) AS boundaries,
        arrayCumSum(arrayMap(x -> x.2, boundaries)) AS queue_depth,
        arrayCumSum(arrayMap(x -> x.3, boundaries)) AS run_depth,
        arrayCumSum(arrayMap(x -> x.4, boundaries)) AS unsplit_depth,
        arrayMap((q, r, u) -> q + r + u, queue_depth, run_depth, unsplit_depth) AS claim_depth,
        arraySum(arrayMap(i -> if(queue_depth[i] > 0 AND run_depth[i] = 0 AND unsplit_depth[i] = 0,
            dateDiff('millisecond', boundaries[i].1, boundaries[i + 1].1), 0),
            arrayEnumerate(arrayPopBack(boundaries)))) AS queue_ms,
        arraySum(arrayMap(i -> if(run_depth[i] > 0,
            dateDiff('millisecond', boundaries[i].1, boundaries[i + 1].1), 0),
            arrayEnumerate(arrayPopBack(boundaries)))) AS run_ms,
        arraySum(arrayMap(i -> if(unsplit_depth[i] > 0 AND run_depth[i] = 0,
            dateDiff('millisecond', boundaries[i].1, boundaries[i + 1].1), 0),
            arrayEnumerate(arrayPopBack(boundaries)))) AS unsplit_ms
    FROM (
        SELECT * FROM (
            SELECT *, arrayFlatten(groupArray(part_groups) OVER (PARTITION BY project, issue_key)) AS all_pg
            FROM (
                SELECT g.project AS project, g.issue_key AS issue_key, g.repo AS repo, g.number AS number,
                    uniqExactIfMerge(g.job_count) AS job_count,
                    uniqExactIfMerge(g.run_only_count) AS run_only_count,
                    uniqExactIfMerge(g.closed_job_count) AS closed_job_count,
                    uniqExactIfMerge(g.closed_run_only_count) AS closed_run_only_count,
                    uniqExactIfMerge(g.open_count) AS open_count,
                    uniqExactIfMerge(g.still_running_count) AS still_running_count,
                    uniqExactIfMerge(g.end_missing_count) AS end_missing_count,
                    uniqExactIfMerge(g.unknown_open_count) AS unknown_open_count,
                    uniqExactIfMerge(g.did_not_run_count) AS did_not_run_count,
                    uniqExactIfMerge(g.invalid_run_count) AS invalid_run_count,
                    uniqExactIfMerge(g.private_repo_count) AS private_repo_count,
                    uniqExactIfMerge(g.queue_missing_count) AS queue_missing_count,
                    uniqExactIfMerge(g.run_missing_count) AS run_missing_count,
                    uniqExactIfMerge(g.unsplit_missing_count) AS unsplit_missing_count,
                    sum(g.no_run_queue_missing) AS no_run_queue_missing,
                    min(g.open_since) AS open_since,
                    min(g.ci_due) AS ci_due,
                    groupArrayArray(g.queue_union) AS queues,
                    groupArrayArray(g.run_union) AS runs,
                    groupArrayArray(g.unsplit_union) AS unsplit,
                    any(g.part_count) AS parts_wanted,
                    groupArray((g.part, g.groups)) AS part_groups
                FROM events.issue_ci_parts AS g
                WHERE (g.project, g.issue_key, g.part_count, g.part, g.computed_at) IN (
                    SELECT project, issue_key, part_count, part, computed_at FROM events.issue_ci_parts_done
                    WHERE (toString(project), issue_key, part_count) IN {stored:Array(Tuple(String, String, UInt64))})
                GROUP BY project, issue_key, repo, number
            )
        )
        WHERE length(arrayDistinct(arrayMap(x -> x.1, all_pg))) = parts_wanted AND length(arrayDistinct(all_pg)) = parts_wanted
            AND arraySort(all_pg) = arraySort(arrayFlatten(arrayMap(x -> arrayResize([x], x.2, x), arrayDistinct(all_pg))))
    )
);

-- The rows a run of the parts refresh (events.issue_ci_parts_refresh) writes for its plan: (the issue it computes, in an
-- array of at most one; its part count; its parts' inputs now: part numbers, weights and fingerprints; the parts it
-- computes; its mark). The refresh passes its plan as this view's one argument, so the server analyses the plan once:
-- it analyses an alias again at each read of it, and it reads a view's parameter as a literal. With the plan's five
-- aliases read in the refresh itself, the refresh's query cost it 1.6 times the analysis.
CREATE OR REPLACE VIEW events.issue_ci_part_rows_of
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH {plan:Tuple(Array(Tuple(String, String)), UInt64, Tuple(Array(UInt64), Array(UInt64), Array(Tuple(UInt64, UInt64, UInt64, UInt64, UInt64, UInt64, UInt64, UInt64))), Array(UInt64), Tuple(DateTime64(3, 'UTC'), String, String))} AS plan,
    plan.1 AS target,
    plan.2 AS n_parts,
    plan.3 AS parts_now,
    plan.4 AS take_parts,
    plan.5 AS through,
    toUInt64(18446744073709551615) AS no_part,
    now64(3, 'UTC') AS computed_at
-- One row per group of each part this run computes (each (repo, number) and the part's total, repo ''),
-- each with its part's group count, weight (its CI rows: jobs and run attempts) and earliest due, so a
-- part is done once all its rows are stored (events.issue_ci_parts_done), a part with no CI rows is one
-- row of no group. A run with a stale issue also writes one row of no issue (part_count 0) that carries its
-- mark; a run with none has the mark 0 and writes no row.
SELECT if(t.p = no_part, '', target[1].1) AS project, if(t.p = no_part, '', target[1].2) AS issue_key,
    if(t.p = no_part, 0, n_parts) AS part_count, if(t.p = no_part, 0, t.p) AS part, computed_at, through,
    parts_now.3[indexOf(parts_now.1, t.p)] AS fingerprint, count() OVER w AS groups,
    parts_now.2[indexOf(parts_now.1, t.p)] AS weight, min(s.ci_due) OVER w AS due,
    s.repo AS repo, s.number AS number, s.job_count AS job_count, s.run_only_count AS run_only_count, s.closed_job_count AS closed_job_count, s.closed_run_only_count AS closed_run_only_count, s.open_count AS open_count, s.still_running_count AS still_running_count, s.end_missing_count AS end_missing_count, s.unknown_open_count AS unknown_open_count, s.did_not_run_count AS did_not_run_count, s.invalid_run_count AS invalid_run_count, s.private_repo_count AS private_repo_count, s.queue_missing_count AS queue_missing_count, s.run_missing_count AS run_missing_count, s.unsplit_missing_count AS unsplit_missing_count, s.no_run_queue_missing AS no_run_queue_missing, s.open_since AS open_since, s.ci_due AS ci_due, s.queue_union AS queue_union, s.run_union AS run_union, s.unsplit_union AS unsplit_union
FROM events.issue_ci_part_sums_of(issues = target, parts = take_parts, part_count = n_parts) AS s
-- Every part number a part count can have and no_part.
RIGHT JOIN (SELECT arrayJoin(arrayPushBack(range(toUInt64(1024)), no_part)) AS p) AS t ON s.part = t.p
WHERE has(arrayPushBack(take_parts, no_part), t.p) AND through.1 > toDateTime64(0, 3, 'UTC')
WINDOW w AS (PARTITION BY t.p);

CREATE MATERIALIZED VIEW IF NOT EXISTS events.issue_ci_parts_refresh
REFRESH EVERY 30 SECOND APPEND TO events.issue_ci_parts EMPTY
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    toUInt64(1500000) AS run_budget,
    toUInt64(1048576) AS fine_count,
    toDateTime64('2200-01-01 00:00:00', 3, 'UTC') AS no_due,
    (SELECT max(through) FROM events.issue_ci_parts) AS mark,
    (SELECT groupArray((p, k, first)) FROM (
        SELECT c.project AS p, c.issue_key AS k, min((c.changed_at, toString(c.project), c.issue_key)) AS first
        FROM events.timeline_changes AS c
        LEFT JOIN (
            SELECT project, issue_key, max(computed_at) AS computed_at FROM events.issue_ci_rows
            WHERE (project, issue_key) IN (SELECT project, issue_key FROM events.timeline_changes
                WHERE changed_at >= mark.1 AND (changed_at, toString(project), issue_key) >= mark)
            GROUP BY project, issue_key
        ) AS s ON s.project = c.project AND s.issue_key = c.issue_key
        WHERE c.changed_at >= mark.1 AND (c.changed_at, toString(c.project), c.issue_key) >= mark
            AND c.changed_at > s.computed_at - INTERVAL 10 SECOND
        GROUP BY p, k
        ORDER BY first
        LIMIT 251)
    ) AS stale,
    (SELECT arrayMap(x -> (toString(tupleElement(x, 1)), tupleElement(x, 2)), arraySlice(stale, 1, 250))) AS candidates,
    (SELECT arrayMap(x -> fine_count, candidates)) AS fine_counts,
    -- The run's plan: (the target, its part count, its parts now as (parts, weights, fingerprints), the parts to
    -- take, the mark). The target is the first candidate heavier than run_budget. Its heads' fine parts
    -- (cityHash64 % 2^20, which each power of two up to 2^20 divides) give each part count's parts by part % n:
    -- a part's weight is the sum of its fine parts' weights, and its fingerprint their XOR of head hashes and
    -- sums. Each step is computed a level below the step that reads it, so the server analyses it once: as
    -- aliases of one level, each read of a step analysed it again.
    (SELECT (target, n_parts, parts_now, take_parts, through) FROM (
        SELECT if(target_at = 0, CAST([], 'Array(Tuple(String, String))'), [target_key]) AS target, n_parts, parts_now,
            -- One part with CI rows a run, a part not computed since the target's first change before a part
            -- computed since then and stale again, and every stale part with no CI rows (each is one row of no
            -- group). A part heavier than the run budget (one head above it) is never taken.
            if(target_at = 0 OR empty(stale_parts), CAST([], 'Array(UInt64)'),
                arrayConcat(if(empty(fresh), arraySlice(computable, 1, 1), [fresh[1]]),
                    arrayFilter((i, w) -> w = 0, stale_parts, stale_weights))) AS take_parts,
            -- The mark: the target's first change while a part not computed since then is left after this run,
            -- else the next issue's. So a target whose CI keeps changing holds the parts refresh for one
            -- computation of each of its parts. Its changes after the mark come back in their order; a part that
            -- changed before it is stale, and the CI due refresh marks the issue changed within a minute.
            -- With no stale issue, 0: a mark stored on an empty store would pass the changes a restored backup brings.
            multiIf(empty(queue), (toDateTime64(0, 3, 'UTC'), '', ''),
                target_at > 0 AND length(fresh) > 1, queue[target_at].3,
                target_at > 0 AND length(queue) > target_at, queue[target_at + 1].3,
                target_at = 0 AND length(queue) > 250, queue[251].3,
                (now64(3, 'UTC') - INTERVAL 10 SECOND, '', '')) AS through
        FROM (
            SELECT target_at, target_key, queue, n_parts, parts_now, stale_parts, stale_weights,
                arrayFilter((i, w) -> w BETWEEN 1 AND run_budget, stale_parts, stale_weights) AS computable,
                arrayFilter(i -> NOT arrayExists(d -> d.1 = i AND d.4 > queue[target_at].3.1, done), computable) AS fresh
            FROM (
                SELECT target_at, target_key, queue, n_parts, parts_now, done,
                    -- A part is stale where it has no done computation with its inputs now, or its earliest due has passed.
                    arrayFilter(i -> NOT arrayExists(d -> d.1 = i AND d.2 = parts_now.3[indexOf(parts_now.1, i)] AND d.3 > now64(3, 'UTC'), done),
                        range(n_parts)) AS stale_parts,
                    arrayMap(i -> parts_now.2[indexOf(parts_now.1, i)], stale_parts) AS stale_weights
                FROM (
                    SELECT target_at, target_key, queue, n_parts,
                        -- Each part's weight and inputs now: (parts, weights, fingerprints); a part with no head has neither.
                        arrayFilter(r -> r.1 = n_parts, rolled) AS rolled_now,
                        (arrayMap(r -> r.2, rolled_now), arrayMap(r -> r.3, rolled_now), arrayMap(r -> r.4, rolled_now)) AS parts_now,
                        -- Its done parts at n_parts: (part, fingerprint, earliest due, computed_at).
                        arrayMap(d -> (d.4, d.6, ifNull(d.7, no_due), d.5), arrayFilter(d -> d.3 = n_parts, target_done)) AS done
                    FROM (
                        -- The newest part count of the target's done parts, while its heaviest part weighs at most
                        -- the budget, else the fewest parts whose heaviest weighs at most half the budget, or, where
                        -- one head weighs more, the fewest parts with the lightest heaviest part.
                        SELECT target_at, target_key, queue, rolled, target_done,
                            toUInt64(greatest(1, multiIf(
                                done_count > 0 AND arrayExists(x -> x.1 = done_count AND x.2 <= run_budget, heaviest_by_count), done_count,
                                arrayExists(x -> x.2 <= intDiv(run_budget, 2), heaviest_by_count), arrayFirst(x -> x.2 <= intDiv(run_budget, 2), heaviest_by_count).1,
                                arrayFirst(x -> x.2 = arrayMin(arrayMap(y -> y.2, heaviest_by_count)), heaviest_by_count).1))) AS n_parts
                        FROM (
                            SELECT plan_row.target_at AS target_at, plan_row.target_key AS target_key, plan_row.rolled AS rolled, q.queue AS queue,
                                arrayFilter(d -> (d.1, d.2) = target_key, done_row.done_all) AS target_done,
                                -- The heaviest part for each part count, and the newest part count of the target's done parts.
                                if(target_at = 0, [], arrayMap(n -> (n, arrayMax(arrayMap(r -> r.3, arrayFilter(r -> r.1 = n, rolled)))),
                                    CAST([2, 4, 8, 16, 32, 64, 128, 256, 512, 1024], 'Array(UInt64)'))) AS heaviest_by_count,
                                arrayReduce('argMax', arrayMap(d -> d.3, target_done), arrayMap(d -> d.5, target_done)) AS done_count
                            FROM (
                                SELECT any(at) AS target_at, any(issue) AS target_key, groupArray((n, i, w, fp)) AS rolled
                                FROM (
                                    SELECT n, toUInt64(part % n) AS i, any(key) AS issue, any(target_pos) AS at, sum(weight) AS w,
                                        (groupBitXor(fingerprint.1), sum(fingerprint.2), sum(fingerprint.3), sum(fingerprint.4),
                                            sum(fingerprint.5), sum(fingerprint.6), sum(fingerprint.7), sum(fingerprint.8)) AS fp
                                    FROM (
                                        SELECT key, part, weight, fingerprint, pos, minIf(pos, issue_weight > run_budget) OVER () AS target_pos
                                        FROM (
                                            SELECT (project, issue_key) AS key, part, weight, fingerprint,
                                                indexOf(candidates, (project, issue_key)) AS pos,
                                                sum(weight) OVER (PARTITION BY project, issue_key) AS issue_weight
                                            FROM events.issue_ci_part_inputs_of(issues = candidates, part_counts = fine_counts)
                                        )
                                    )
                                    ARRAY JOIN CAST([1, 2, 4, 8, 16, 32, 64, 128, 256, 512, 1024], 'Array(UInt64)') AS n
                                    WHERE pos = target_pos
                                    GROUP BY n, i
                                )
                            ) AS plan_row
                            CROSS JOIN (
                                SELECT groupArray((toString(project), issue_key, part_count, part, computed_at, fingerprint, due)) AS done_all
                                FROM events.issue_ci_parts_done
                                WHERE (toString(project), issue_key) IN candidates
                            ) AS done_row
                            CROSS JOIN (SELECT stale AS queue) AS q
                        )
                    )
                )
            )
        )
    )) AS plan
SELECT * FROM events.issue_ci_part_rows_of(plan = assumeNotNull(plan))
-- parallel_distributed_insert_select = 0: above 0 (ClickHouse 26.8's default is 2) the refresh's INSERT ... SELECT
-- first looks up the table its SELECT reads, and for the view call in its FROM evaluates the plan argument without
-- the query's WITH clause, so every run fails before it reads a row (Code 46, refresh failed). The store has no
-- Distributed table and reads no parallel replicas, so 0 gives nothing up.
SETTINGS join_use_nulls = 0, max_threads = 2, query_plan_join_swap_table = 0, parallel_distributed_insert_select = 0;

-- The rows a run of the CI refresh (events.issue_ci_rows_refresh) stores for its plan: (the issue it publishes with its
-- part count and parts_at, in an array of at most one; its batch; the issues it touches; its mark). As with
-- events.issue_ci_part_rows_of, the refresh passes its plan as this view's one argument, so the server analyses the plan
-- once; with the plan's four aliases read in the refresh itself, the refresh's query cost it 1.5 times the analysis.
-- A published row carries its parts' parts_at, a touched row the parts_at of the row it copies, a batch row none.
-- A batch issue with no CI gets an empty row; the published issue gets none, so where events.issue_ci_published_of
-- gives no row of it (a part gone since the plan), the run stores nothing of it, not an empty row that reads as covered.
CREATE OR REPLACE VIEW events.issue_ci_rows_of
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH {plan:Tuple(Array(Tuple(String, String, UInt64, DateTime64(3, 'UTC'))), Array(Tuple(String, String)), Array(Tuple(String, String)), Tuple(DateTime64(3, 'UTC'), String, String))} AS plan,
    plan.1 AS published,
    plan.2 AS batch_issues,
    plan.3 AS touched,
    plan.4 AS through,
    (SELECT arrayMap(r -> (r.1, r.2, r.3), published)) AS stored_parts
SELECT project, issue_key, groupArrayArray(wait_rows) AS ci_waits, groupArrayArray(total_rows) AS ci_total, min(due) AS ci_due,
    groupArrayArray(claim_rows) AS ci_claims, through, now64(3, 'UTC') AS computed_at, max(from_parts) AS parts_at
FROM (
    SELECT project, issue_key,
        groupArrayIf(tuple(repo, number, job_count, run_only_count, open_count, still_running_count, end_missing_count, unknown_open_count, open_since,
            did_not_run_count, invalid_run_count, observed_queue_seconds, observed_run_seconds, observed_unsplit_seconds, unsplit_share, queue_missing_count, run_missing_count, unsplit_missing_count), repo != '') AS wait_rows,
        groupArrayIf(tuple(job_count, run_only_count, open_count, still_running_count, end_missing_count, unknown_open_count, open_since, did_not_run_count,
            invalid_run_count, observed_queue_seconds, observed_run_seconds, observed_unsplit_seconds, unsplit_share, queue_missing_count, run_missing_count, unsplit_missing_count), repo = '') AS total_rows,
        minIf(ci_due, repo = '') AS due, groupArrayArrayIf(ci_claims, repo = '') AS claim_rows,
        if(has(arrayMap(r -> (r.1, r.2), published), (project, issue_key)),
            toNullable(arrayFirst(r -> (r.1, r.2) = (project, issue_key), published).4), NULL) AS from_parts
    FROM (
        SELECT * FROM events.issue_ci_summary_of(issues = batch_issues)
        UNION ALL
        SELECT * FROM events.issue_ci_published_of(stored = stored_parts)
    )
    GROUP BY project, issue_key
    UNION ALL
    SELECT toString(project), issue_key, ci_waits, ci_total, ci_due, ci_claims, parts_at FROM events.issue_ci_rows FINAL
    WHERE (toString(project), issue_key) IN touched AND (ci_due IS NULL OR ci_due > now64(3, 'UTC'))
    UNION ALL
    SELECT tupleElement(x, 1), tupleElement(x, 2), [], [], NULL, [], NULL
    FROM (SELECT arrayJoin(batch_issues) AS x)
)
GROUP BY project, issue_key;

ALTER TABLE events.issue_ci_rows_refresh MODIFY QUERY
WITH
    toUInt64(1500000) AS run_budget,
    toUInt64(1048576) AS fine_count,
    CAST((0, 0, 0, 0, 0, 0, 0, 0), 'Tuple(UInt64, UInt64, UInt64, UInt64, UInt64, UInt64, UInt64, UInt64)') AS no_inputs,
    (SELECT max(through) FROM events.issue_ci_rows) AS mark,
    (SELECT groupArray((p, k, first)) FROM (
        SELECT c.project AS p, c.issue_key AS k, min((c.changed_at, toString(c.project), c.issue_key)) AS first
        FROM events.timeline_changes AS c
        LEFT JOIN (
            SELECT project, issue_key, max(computed_at) AS computed_at FROM events.issue_ci_rows
            WHERE (project, issue_key) IN (SELECT project, issue_key FROM events.timeline_changes
                WHERE changed_at >= mark.1 AND (changed_at, toString(project), issue_key) >= mark)
            GROUP BY project, issue_key
        ) AS s ON s.project = c.project AND s.issue_key = c.issue_key
        WHERE c.changed_at >= mark.1 AND (c.changed_at, toString(c.project), c.issue_key) >= mark
            AND c.changed_at > s.computed_at - INTERVAL 10 SECOND
        GROUP BY p, k
        ORDER BY first
        LIMIT 251)
    ) AS stale,
    (SELECT arrayMap(x -> (toString(tupleElement(x, 1)), tupleElement(x, 2)), arraySlice(stale, 1, 250))) AS candidates,
    (SELECT arrayMap(x -> fine_count, candidates)) AS fine_counts,
    -- The run's plan: (the issue it publishes, the batch, the touched issues, the mark). Each candidate's weight
    -- and each checked issue's parts' inputs now come from the heads' fine parts (cityHash64 % 2^20, which
    -- each power of two up to 2^20 divides): a part of part count n is the fine parts with part % n, its
    -- weight their sum and its fingerprint their XOR of head hashes and sums. Each step is computed a level
    -- below the step that reads it, so the server analyses it once.
    (SELECT (published, batch_issues, touched, through) FROM (
        SELECT published, batch_issues,
            -- A published issue this run passes, with its parts' inputs unchanged, gets its stored row again,
            -- now (the row a publish would store, while its earliest due time is ahead), so it reads as covered.
            arrayFilter(x -> has(unchanged, x), arrayMap(x -> (toString(tupleElement(x, 1)), tupleElement(x, 2)), arraySlice(queue, 1, taken))) AS touched,
            multiIf(notEmpty(published), queue_mark, length(queue) > taken, queue[taken + 1].3,
                (now64(3, 'UTC') - INTERVAL 10 SECOND, '', '')) AS through
        FROM (
            SELECT queue, queue_mark, published, unchanged, taken,
                arrayMap(x -> (toString(tupleElement(x, 1)), tupleElement(x, 2)),
                    arrayFilter((x, w) -> w <= run_budget, arraySlice(queue, 1, taken), arraySlice(weights, 1, taken))) AS batch_issues
            FROM (
                SELECT queue, queue_mark, weights, published,
                    -- With no issue to publish, the issues in queue order while the weights of those at most run_budget
                    -- sum to at most run_budget. An issue over run_budget passes to the parts refresh and adds nothing.
                    if(notEmpty(published), 0, arrayCount(c -> c <= run_budget, arrayCumSum(arrayMap(w -> if(w > run_budget, 0, w), weights)))) AS taken,
                    -- The queue's issues heavier than run_budget whose newest CI row a publish stored from their parts:
                    -- a change outside their CI (a comment, a stage) makes them stale, but leaves no part to compute
                    -- again. Each is unchanged while every part of that publish is done, computed no later than it,
                    -- with the inputs now it was computed from (a part with no head: none).
                    arrayMap(r -> (r.1, r.2), arrayFilter(r -> arrayCount(d -> d.1 = r.1 AND d.2 = r.2 AND d.3 = r.3, done_all) = r.3
                        AND arrayAll(d -> d.1 != r.1 OR d.2 != r.2 OR d.3 != r.3 OR (d.6 <= r.4
                            AND d.5 = if(indexOf(now_keys, (d.1, d.2, d.4)) = 0, no_inputs, fingerprints_now[indexOf(now_keys, (d.1, d.2, d.4))])), done_all),
                        current)) AS unchanged
                FROM (
                    SELECT q.queue AS queue, q.queue_mark AS queue_mark, r.ready AS published, d.done_all AS done_all,
                        arrayMap(c -> arrayFirst(x -> (x.1, x.2) = c, p.rolled).5,
                            arrayMap(x -> (toString(tupleElement(x, 1)), tupleElement(x, 2)), arraySlice(q.queue, 1, 250))) AS weights,
                        arrayDistinct(arrayMap(x -> (x.1, x.2, x.3, assumeNotNull(x.7)), arrayFilter(x -> x.3 > 0, p.rolled))) AS current,
                        arrayMap(x -> (x.1, x.2, x.4), arrayFilter(x -> x.3 > 0, p.rolled)) AS now_keys,
                        arrayMap(x -> x.6, arrayFilter(x -> x.3 > 0, p.rolled)) AS fingerprints_now
                    FROM (
                        SELECT groupArray((project, issue_key, pc, p, w, fp, pa)) AS rolled
                        FROM (
                            SELECT project, issue_key, pc, if(pc = 0, 0, part % pc) AS p, any(issue_weight) AS w,
                                (groupBitXor(fingerprint.1), sum(fingerprint.2), sum(fingerprint.3), sum(fingerprint.4),
                                    sum(fingerprint.5), sum(fingerprint.6), sum(fingerprint.7), sum(fingerprint.8)) AS fp,
                                any(published_at) AS pa
                            FROM (
                                -- The part count to check: that of the parts a publish stored the issue's newest CI row
                                -- from, where the issue is heavier than run_budget.
                                SELECT f.project AS project, f.issue_key AS issue_key, f.part AS part, f.fingerprint AS fingerprint,
                                    f.issue_weight AS issue_weight, if(f.issue_weight > run_budget, pub.part_count, 0) AS pc,
                                    pub.parts_at AS published_at
                                FROM (
                                    SELECT project, issue_key, part, fingerprint, sum(weight) OVER (PARTITION BY project, issue_key) AS issue_weight
                                    FROM events.issue_ci_part_inputs_of(issues = candidates, part_counts = fine_counts)
                                ) AS f
                                LEFT JOIN (
                                    SELECT d.project AS project, d.issue_key AS issue_key, any(d.part_count) AS part_count, any(d.computed_at) AS parts_at
                                    FROM (
                                        SELECT toString(project) AS project, issue_key, part_count, computed_at FROM events.issue_ci_parts_done
                                        WHERE (toString(project), issue_key) IN candidates
                                    ) AS d
                                    INNER JOIN (
                                        SELECT toString(project) AS project, issue_key, argMax(tuple(parts_at), computed_at).1 AS parts_at FROM events.issue_ci_rows
                                        WHERE (toString(project), issue_key) IN candidates
                                        GROUP BY project, issue_key
                                    ) AS s ON s.project = d.project AND s.issue_key = d.issue_key AND s.parts_at = d.computed_at
                                    GROUP BY project, issue_key
                                ) AS pub ON pub.project = f.project AND pub.issue_key = f.issue_key
                            )
                            GROUP BY project, issue_key, pc, p
                        )
                    ) AS p
                    -- The issue to publish: the one whose parts are ready with the oldest parts_at (events.issue_ci_parts_state),
                    -- as (project, issue_key, part count, parts_at), in an array of at most one.
                    CROSS JOIN (
                        SELECT groupArray((project, issue_key, part_count, parts_at)) AS ready FROM (
                            SELECT toString(project) AS project, issue_key, part_count, parts_at FROM events.issue_ci_parts_state
                            WHERE state = 'ready to publish' ORDER BY parts_at LIMIT 1)
                    ) AS r
                    CROSS JOIN (
                        SELECT groupArray((toString(project), issue_key, part_count, part, fingerprint, computed_at)) AS done_all
                        FROM events.issue_ci_parts_done
                        WHERE (toString(project), issue_key) IN candidates
                    ) AS d
                    CROSS JOIN (SELECT stale AS queue, mark AS queue_mark) AS q
                )
            )
        )
    )) AS plan
SELECT * FROM events.issue_ci_rows_of(plan = assumeNotNull(plan))
-- parallel_distributed_insert_select = 0: as in the parts refresh, above 0 every run fails at analysis (Code 46).
SETTINGS join_use_nulls = 0, max_threads = 2, query_plan_join_swap_table = 0, parallel_distributed_insert_select = 0;

-- The CI due refresh (20261223060000_stored_ci_segments) marks changed, each minute, each issue whose stored CI
-- has passed its ci_due, and now also each issue whose parts are stale (events.issue_ci_parts_state) while it
-- still weighs more than the run budget: a part whose inputs changed, which the parts refresh may have passed
-- while it computed the issue's other parts, or whose earliest due has passed. The parts refresh then takes the
-- issue again and computes those parts. An issue with a part it cannot compute (one head heavier than its run
-- budget) stays 'parts stale' and is marked each minute. An issue whose weight now is at most the run budget is
-- left: its parts stay stale until their TTL, no parts run takes it (the parts refresh targets an issue heavier
-- than the budget), and the CI refresh stores it in a batch on its next change, so a mark each minute would give
-- it a batch each minute and no part back.
ALTER TABLE events.timeline_changes_ci_due MODIFY QUERY
WITH toUInt64(1500000) AS run_budget
SELECT DISTINCT project, issue_key FROM (
    SELECT project, issue_key FROM events.issue_ci_rows FINAL WHERE ci_due <= now64(3, 'UTC')
    UNION ALL
    SELECT project, issue_key FROM events.issue_ci_parts_state WHERE state = 'parts stale' AND weight_now > run_budget
)
SETTINGS join_use_nulls = 0;

ALTER TABLE events.issue_ci_rows COMMENT COLUMN ci_claims 'The union of the issue''s CI claims (a closed job''s queue and execution, a completed jobless workflow attempt), each a claim of rank 1 on a stage visit''s time; a row stored before migration 20270102132019 holds the raw claims until the one-time rewrite in REFERENCE.md stores their union';

-- legion_dispatch_reader reads them, as it reads events.issue_ci_rows; legion_reader does not.
GRANT ON CLUSTER events SELECT ON events.pull_request_heads_part_of, SELECT ON events.issue_ci_run_attempts_part_of, SELECT ON events.issue_ci_jobs_part_of, SELECT ON events.issue_ci_runs_part_of, SELECT ON events.issue_ci_observations_part_of, SELECT ON events.issue_ci_part_sums_of, SELECT ON events.issue_ci_parts, SELECT ON events.issue_ci_parts_done, SELECT ON events.issue_ci_parts_state, SELECT ON events.issue_ci_part_inputs_of, SELECT ON events.issue_ci_published_of, SELECT ON events.issue_ci_part_rows_of, SELECT ON events.issue_ci_rows_of
    TO legion_dispatch_reader;
