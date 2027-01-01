-- The delivery ledger's first part (INFRA-3663): every workflow_job and workflow_run delivery kept
-- under its GitHub delivery GUID and its run attempt; the record of each authoritative read a
-- reader already sends (events.authoritative_reads); the checks that decide whether a record is
-- complete; and the coverage that complete records give. Coverage is, per repository, the fixed
-- 15-minute UTC windows of created runs and the job sets of completed attempts that a complete
-- record lists and the store holds, with each hole and each absent object shown. The ledger sends
-- no GitHub request: it reads only rows that the listener and the readers write. REFERENCE.md ("The
-- delivery ledger") says what each table, view and column holds and what the coverage certifies.
--
-- This part writes no record and repairs nothing. No login may insert into
-- events.authoritative_reads yet: that grant waits for the readers' logins. Storing an object that
-- a record lists and the store lacks, and reading a missed delivery, wait for later parts.
--
-- Every statement can run again over what it made (IF NOT EXISTS, OR REPLACE), as the runner sends
-- the whole file again after a statement that failed.

-- Each workflow_job delivery, one row per GUID: events.ci_jobs keeps one row per job attempt, the
-- highest action's, so a second delivery of the same action with another conclusion replaces the
-- first there. Here both stay, and the same GUID delivered again is one row. The view reads each row
-- inserted into events.ci_jobs before any merge. Rows start at this migration: a delivery stored
-- before it is in events.ci_jobs alone.
CREATE TABLE IF NOT EXISTS events.ci_job_deliveries (
    repository String,
    run_id UInt64,
    run_attempt UInt32,
    job_id UInt64,
    delivery_id String,
    action LowCardinality(String),
    action_rank UInt8,
    status LowCardinality(String),
    conclusion LowCardinality(String),
    name String,
    head_sha String,
    created_at Nullable(DateTime64(3, 'UTC')),
    started_at Nullable(DateTime64(3, 'UTC')),
    completed_at Nullable(DateTime64(3, 'UTC')),
    received_at DateTime64(3, 'UTC'),
    written_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (repository, run_id, run_attempt, job_id, delivery_id)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.ci_job_deliveries_mv TO events.ci_job_deliveries
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT repository, run_id, run_attempt, job_id, delivery_id, action, action_rank, status, conclusion, name, head_sha,
    created_at, started_at, completed_at, received_at, written_at
FROM events.ci_jobs;

-- Each workflow_run delivery, one row per GUID, as events.ci_job_deliveries keeps each job's.
CREATE TABLE IF NOT EXISTS events.ci_run_deliveries (
    repository String,
    run_id UInt64,
    run_attempt UInt32,
    delivery_id String,
    action LowCardinality(String),
    action_rank UInt8,
    status LowCardinality(String),
    conclusion LowCardinality(String),
    workflow_id UInt64,
    name String,
    path String,
    event LowCardinality(String),
    head_sha String,
    created_at Nullable(DateTime64(3, 'UTC')),
    run_started_at Nullable(DateTime64(3, 'UTC')),
    updated_at Nullable(DateTime64(3, 'UTC')),
    received_at DateTime64(3, 'UTC'),
    written_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (repository, run_id, run_attempt, delivery_id)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.ci_run_deliveries_mv TO events.ci_run_deliveries
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT repository, run_id, run_attempt, delivery_id, action, action_rank, status, conclusion, workflow_id, name, path, event,
    head_sha, created_at, run_started_at, updated_at, received_at, written_at
FROM events.ci_runs;

-- One row per completed authoritative read a reader sends as main sends it: a runs listing of a
-- created range with every page (kind workflow_run), or the whole jobs listing of one run attempt
-- (kind workflow_job). login is the inserting user and recorded_at the server's clock at the insert:
-- both are MATERIALIZED, so an insert that names either is refused, and a reader cannot record a
-- read as another reader's. The same read_id inserted again by the same login is one row.
CREATE TABLE IF NOT EXISTS events.authoritative_reads (
    repository String,
    kind LowCardinality(String),
    read_id String,
    login LowCardinality(String) MATERIALIZED currentUser(),
    request String,
    created_from Nullable(DateTime('UTC')),
    created_to Nullable(DateTime('UTC')),
    run_id UInt64,
    run_attempt UInt32,
    attempt_status LowCardinality(String),
    per_page UInt16,
    total_count Nullable(UInt64),
    started_at DateTime64(3, 'UTC'),
    finished_at DateTime64(3, 'UTC'),
    pages Array(Tuple(page UInt32, status UInt16, total_count Nullable(UInt64), objects UInt32)),
    objects Array(Tuple(page UInt32, id UInt64, run_attempt UInt32, status String, conclusion String, created_at Nullable(DateTime('UTC')))),
    recorded_at DateTime64(3, 'UTC') MATERIALIZED now64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (repository, kind, login, read_id)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

-- The repositories and kinds each reader's records count for and its coverage view holds. A
-- repository is owner/name, owner/* for each repository of an owner, or * for a kind no recorded
-- read covers. A record whose login, repository and kind match no row here advances nothing.
CREATE OR REPLACE VIEW events.delivery_reader_scopes
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT login, repository, kind
FROM VALUES('login String, repository String, kind String',
    ('spend_loader', 'theorem-labs/*', 'workflow_run'),
    ('spend_loader', 'theorem-labs/*', 'workflow_job'),
    ('spend_loader', 'cybermonklabs/*', 'workflow_run'),
    ('spend_loader', 'cybermonklabs/*', 'workflow_job'),
    ('spend_loader', '*', 'pull_request'),
    ('spend_loader', '*', 'issues'),
    ('spend_loader', '*', 'push'),
    ('spend_loader', '*', 'repository_ruleset'),
    ('spend_loader', '*', 'repository'),
    ('ci_lane_alert', 'theorem-labs/agent-infra', 'workflow_job'),
    ('ci_lane_alert', '*', 'deployment_review'),
    ('ci_lane_alert', '*', 'check_run'),
    ('deploy_state', 'theorem-labs/agent-infra', 'workflow_job'),
    ('deploy_state', '*', 'deployment_status'),
    ('trial_measure', 'theorem-labs/*', 'workflow_job'),
    ('trial_measure', 'cybermonklabs/*', 'workflow_job'),
    ('review_dates', '*', 'issues'),
    ('renovate', '*', 'push'),
    ('renovate', '*', 'release'),
    ('renovate', '*', 'pull_request'),
    ('memory_experiment', '*', 'pull_request'),
    ('memory_experiment', '*', 'pull_request_review'),
    ('memory_experiment', '*', 'issue_comment'),
    ('board_audit', '*', 'push'),
    ('ctx_context_dispatch', '*', 'issue_comment'),
    ('ctx_context_dispatch', '*', 'pull_request_review'),
    ('ctx_context_dispatch', '*', 'pull_request_review_comment'));

-- Each record with the first check it fails, in this order, as reason; complete when it fails none.
-- A total_count of 0 from pages that all answered 200 is complete: the range or the attempt had none.
CREATE OR REPLACE VIEW events.authoritative_read_checks
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    ifNull(r.total_count, 0) AS total,
    if(r.per_page = 0, toUInt64(0), greatest(toUInt64(1), intDiv(total + r.per_page - 1, r.per_page))) AS expected_pages,
    arrayMap(p -> toUInt64(p.page), r.pages) AS page_numbers,
    arrayMap(o -> o.page, r.objects) AS object_pages,
    arrayExists(pattern -> pattern = '*' OR pattern = r.repository
        OR (endsWith(pattern, '/*') AND startsWith(r.repository, substring(pattern, 1, length(pattern) - 1))), s.patterns) AS in_scope,
    r.created_from IS NOT NULL AND r.created_to IS NOT NULL AND r.created_from <= r.created_to
        AND toDateTime64(r.created_to, 3, 'UTC') + INTERVAL 5 MINUTE <= r.started_at
        AND r.run_id = 0 AND r.run_attempt = 0
        AND arrayAll(o -> o.created_at IS NOT NULL AND o.created_at >= r.created_from AND o.created_at <= r.created_to AND o.run_attempt >= 1, r.objects) AS closed_range,
    r.run_id > 0 AND r.run_attempt > 0 AND r.attempt_status = 'completed'
        AND arrayAll(o -> o.status = 'completed' AND o.run_attempt = r.run_attempt, r.objects) AS closed_attempt
SELECT
    r.repository AS repository, r.kind AS kind, r.login AS login, r.read_id AS read_id, r.request AS request,
    r.created_from AS created_from, r.created_to AS created_to, r.run_id AS run_id, r.run_attempt AS run_attempt,
    r.attempt_status AS attempt_status, r.per_page AS per_page, r.total_count AS total_count,
    r.started_at AS started_at, r.finished_at AS finished_at, r.recorded_at AS recorded_at,
    length(r.pages) AS page_count, length(r.objects) AS object_count, r.objects AS objects,
    multiIf(
        NOT in_scope, 'out of scope',
        r.kind NOT IN ('workflow_run', 'workflow_job'), 'unknown kind',
        arrayExists(p -> p.status != 200, r.pages), 'refused page',
        r.total_count IS NULL OR r.per_page = 0, 'no total count',
        arraySort(page_numbers) != range(toUInt64(1), expected_pages + 1), 'missing pages',
        arrayExists(p -> isNull(p.total_count) OR assumeNotNull(p.total_count) != total, r.pages), 'inconsistent totals',
        length(arrayDistinct(arrayMap(o -> o.id, r.objects))) != length(r.objects), 'duplicate identities',
        length(r.objects) != total OR (r.kind = 'workflow_run' AND total >= 1000), 'short record',
        arraySum(arrayMap(p -> p.objects, r.pages)) != length(r.objects)
            OR arrayExists(p -> p.objects != countEqual(object_pages, p.page) OR (p.page < expected_pages AND p.objects != r.per_page), r.pages), 'page sizes',
        r.started_at > r.finished_at OR r.started_at > r.recorded_at, 'open interval',
        r.kind = 'workflow_run' AND NOT closed_range, 'open interval',
        r.kind = 'workflow_job' AND NOT closed_attempt, 'open interval',
        '') AS reason,
    reason = '' AS complete
FROM events.authoritative_reads AS r FINAL
LEFT JOIN (SELECT login, kind, groupArray(repository) AS patterns FROM events.delivery_reader_scopes GROUP BY login, kind) AS s
    ON s.login = r.login AND s.kind = r.kind;

-- Each object a complete record lists, with the highest action the store holds for it where
-- consumers read it (events.ci_runs by run attempt, events.ci_jobs by job attempt) and the rank its
-- listed status stands for on the same scale: runs requested 1, in_progress 2, completed 3; jobs
-- queued 1, waiting 2, in_progress 3, completed 4. stored_rank is 0 where the store holds none.
CREATE OR REPLACE VIEW events.delivery_record_objects
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT l.repository AS repository, l.kind AS kind, l.login AS login, l.read_id AS read_id, l.finished_at AS finished_at,
    l.run_id AS run_id, l.run_attempt AS run_attempt, l.job_id AS job_id, l.listed_status AS listed_status,
    l.listed_conclusion AS listed_conclusion, l.created_at AS created_at, l.window_start AS window_start,
    l.listed_rank AS listed_rank, ifNull(s.stored_rank, 0) AS stored_rank
FROM (
    SELECT repository, kind, login, read_id, finished_at,
        if(kind = 'workflow_run', o.id, run_id) AS run_id,
        o.run_attempt AS run_attempt,
        if(kind = 'workflow_job', o.id, toUInt64(0)) AS job_id,
        o.status AS listed_status, o.conclusion AS listed_conclusion, o.created_at AS created_at,
        if(kind = 'workflow_run' AND o.created_at IS NOT NULL, toStartOfInterval(assumeNotNull(o.created_at), INTERVAL 15 MINUTE), NULL) AS window_start,
        toUInt8(if(kind = 'workflow_run',
            multiIf(o.status = 'completed', 3, o.status = 'in_progress', 2, 1),
            multiIf(o.status = 'completed', 4, o.status = 'in_progress', 3, o.status = 'waiting', 2, 1))) AS listed_rank
    FROM events.authoritative_read_checks
    ARRAY JOIN objects AS o
    WHERE complete
) AS l
LEFT JOIN (
    SELECT 'workflow_run' AS kind, repository, run_id, run_attempt, toUInt64(0) AS job_id, max(action_rank) AS stored_rank
    FROM events.ci_runs
    WHERE (repository, run_id) IN (
        SELECT repository, arrayJoin(arrayMap(o -> o.id, objects)) FROM events.authoritative_reads WHERE kind = 'workflow_run')
    GROUP BY repository, run_id, run_attempt
    UNION ALL
    SELECT 'workflow_job' AS kind, repository, run_id, run_attempt, job_id, max(action_rank) AS stored_rank
    FROM events.ci_jobs
    WHERE (repository, run_id, run_attempt) IN (
        SELECT repository, run_id, run_attempt FROM events.authoritative_reads WHERE kind = 'workflow_job')
    GROUP BY repository, run_id, run_attempt, job_id
) AS s
    ON s.kind = l.kind AND s.repository = l.repository AND s.run_id = l.run_id AND s.run_attempt = l.run_attempt AND s.job_id = l.job_id;

-- Each object that a complete record lists and the store lacks (no delivery) or holds at an
-- earlier status than the record (behind the record), once per object however many records or
-- deliveries name it, with the newest such record's read.
CREATE OR REPLACE VIEW events.delivery_absent_objects
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT repository, kind, run_id, run_attempt, job_id,
    max(o.listed_rank) AS highest_listed_rank, min(o.stored_rank) AS lowest_stored_rank,
    if(lowest_stored_rank = 0, 'no delivery', 'behind the record') AS reason,
    argMax(o.listed_status, o.finished_at) AS newest_listed_status, argMax(o.listed_conclusion, o.finished_at) AS newest_listed_conclusion,
    any(o.window_start) AS run_window_start, uniqExact(o.login, o.read_id) AS records,
    argMax(o.login, o.finished_at) AS newest_login, argMax(o.read_id, o.finished_at) AS newest_read_id, max(o.finished_at) AS newest_finished_at
FROM (SELECT * FROM events.delivery_record_objects WHERE stored_rank < listed_rank) AS o
GROUP BY repository, kind, run_id, run_attempt, job_id;

-- Each 15-minute UTC window of each repository from the first window an in-scope runs record
-- touches up to the last closed window: matched where a complete record covers the whole window and
-- the store holds each run it lists there, including a window in which it lists none. Otherwise
-- reason says why: absent objects (a complete record covers it, and a run it lists there is absent,
-- delivery_absent_objects), or the reason of the newest in-scope record that overlaps it (short
-- record, refused page, ...), or no record yet.
CREATE OR REPLACE VIEW events.delivery_windows
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH toUInt32(intDiv(toUnixTimestamp(now()), 900) - 1) AS last_closed_slot
SELECT e.repository AS repository, toDateTime(toUInt64(e.slot) * 900, 'UTC') AS window_start,
    toDateTime(toUInt64(e.slot) * 900 + 900, 'UTC') AS window_end,
    toUInt8(ifNull(w.matched, 0)) AS matched,
    multiIf(ifNull(w.matched, 0) = 1, '', ifNull(w.covered, 0) = 1, 'absent objects', ifNull(w.newest_reason, '') != '', w.newest_reason, 'no record yet') AS reason
FROM (
    SELECT repository, arrayJoin(range(first_slot, greatest(last_slot, last_closed_slot) + 1)) AS slot
    FROM (
        SELECT repository, toUInt32(min(intDiv(toUnixTimestamp(assumeNotNull(created_from)), 900))) AS first_slot,
            toUInt32(max(intDiv(toUnixTimestamp(assumeNotNull(created_to)), 900))) AS last_slot
        FROM events.authoritative_read_checks
        WHERE kind = 'workflow_run' AND reason != 'out of scope' AND created_from IS NOT NULL AND created_to IS NOT NULL
            AND created_from <= created_to
        GROUP BY repository)
) AS e
LEFT JOIN (
    SELECT repository, slot, max(record_matched) AS matched, max(complete) AS covered,
        argMaxIf(reason, finished_at, NOT complete) AS newest_reason
    FROM (
        SELECT c.repository AS repository, c.complete AS complete, c.reason AS reason, c.finished_at AS finished_at, c.slot AS slot,
            c.complete AND ifNull(a.absent, 0) = 0 AS record_matched
        FROM (
            SELECT repository, login, read_id, complete, reason, finished_at,
                toUInt32(arrayJoin(if(complete,
                    range(toUInt32(intDiv(toUnixTimestamp(assumeNotNull(created_from)) + 899, 900)), toUInt32(intDiv(toUnixTimestamp(assumeNotNull(created_to)) + 1, 900))),
                    range(toUInt32(intDiv(toUnixTimestamp(assumeNotNull(created_from)), 900)), toUInt32(intDiv(toUnixTimestamp(assumeNotNull(created_to)), 900) + 1))))) AS slot
            FROM events.authoritative_read_checks
            WHERE kind = 'workflow_run' AND reason != 'out of scope' AND created_from IS NOT NULL AND created_to IS NOT NULL
                AND created_from <= created_to
        ) AS c
        LEFT JOIN (
            SELECT repository, login, read_id, toUInt32(intDiv(toUnixTimestamp(assumeNotNull(window_start)), 900)) AS slot, count() AS absent
            FROM events.delivery_record_objects
            WHERE kind = 'workflow_run' AND stored_rank < listed_rank AND window_start IS NOT NULL
            GROUP BY repository, login, read_id, slot
        ) AS a ON a.repository = c.repository AND a.login = c.login AND a.read_id = c.read_id AND a.slot = c.slot)
    GROUP BY repository, slot
) AS w ON w.repository = e.repository AND w.slot = e.slot;

-- The coverage: per repository, for workflow_run, one row (row = 'reconciled') with origin, the
-- start of the first matched window, and reconciled_through, the end of the unbroken run of matched
-- windows from origin, and one row (row = 'hole') for each unmatched window after it, with its
-- reason; a later matched window never moves reconciled_through past a hole. For workflow_job, one
-- row (row = 'attempt') per run attempt an in-scope record names, covered where a complete record
-- lists its whole job set and the store holds each job. certifies says what a row proves.
CREATE OR REPLACE VIEW events.delivery_coverage
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT repository, 'workflow_run' AS kind, 'reconciled' AS row,
    if(origin_index = 0, NULL, toNullable(windows[origin_index].1)) AS origin,
    if(origin_index = 0, NULL, toNullable(if(hole_index = 0, windows[length(windows)].1 + 900, windows[hole_index].1))) AS reconciled_through,
    CAST(NULL AS Nullable(DateTime('UTC'))) AS window_start, CAST(NULL AS Nullable(DateTime('UTC'))) AS window_end,
    toUInt64(0) AS run_id, toUInt32(0) AS run_attempt, toUInt8(origin_index != 0) AS covered,
    if(origin_index = 0, 'no matched window', '') AS reason,
    'which runs were created in each window inside [origin, reconciled_through), including that a workflow had none, and not the newest attempt or current status of any run' AS certifies
FROM (
    SELECT repository, arraySort(groupArray((window_start, matched))) AS windows,
        arrayFirstIndex(x -> x.2 = 1, windows) AS origin_index,
        arrayFirstIndex((x, i) -> i > origin_index AND x.2 = 0, windows, arrayEnumerate(windows)) AS hole_index
    FROM events.delivery_windows
    GROUP BY repository)
UNION ALL
SELECT w.repository AS repository, 'workflow_run' AS kind, 'hole' AS row, NULL AS origin, NULL AS reconciled_through,
    toNullable(w.window_start) AS window_start, toNullable(w.window_end) AS window_end,
    toUInt64(0) AS run_id, toUInt32(0) AS run_attempt, toUInt8(0) AS covered, w.reason AS reason,
    'nothing: a consumer of this window makes its own read' AS certifies
FROM events.delivery_windows AS w
LEFT JOIN (
    SELECT repository, arraySort(groupArray((window_start, matched))) AS windows,
        arrayFirstIndex(x -> x.2 = 1, windows) AS origin_index,
        arrayFirstIndex((x, i) -> i > origin_index AND x.2 = 0, windows, arrayEnumerate(windows)) AS hole_index,
        if(origin_index = 0, windows[1].1, if(hole_index = 0, windows[length(windows)].1 + 900, windows[hole_index].1)) AS holes_from
    FROM events.delivery_windows
    GROUP BY repository
) AS h ON h.repository = w.repository
WHERE w.matched = 0 AND w.window_start >= h.holes_from
UNION ALL
SELECT repository, 'workflow_job' AS kind, 'attempt' AS row, NULL AS origin, NULL AS reconciled_through,
    CAST(NULL AS Nullable(DateTime('UTC'))) AS window_start, CAST(NULL AS Nullable(DateTime('UTC'))) AS window_end,
    run_id, run_attempt, covered,
    multiIf(covered = 1, '', listed = 1, 'absent objects', newest_reason) AS reason,
    if(covered = 1, 'the job set of this completed attempt, and not that no newer attempt exists', 'nothing: a consumer of this attempt makes its own read') AS certifies
FROM (
    SELECT c.repository AS repository, c.run_id AS run_id, c.run_attempt AS run_attempt,
        toUInt8(max(c.complete AND ifNull(a.absent, 0) = 0)) AS covered, toUInt8(max(c.complete)) AS listed,
        argMaxIf(c.reason, c.finished_at, NOT c.complete) AS newest_reason
    FROM events.authoritative_read_checks AS c
    LEFT JOIN (
        SELECT repository, login, read_id, count() AS absent
        FROM events.delivery_record_objects
        WHERE kind = 'workflow_job' AND stored_rank < listed_rank
        GROUP BY repository, login, read_id
    ) AS a ON a.repository = c.repository AND a.login = c.login AND a.read_id = c.read_id
    WHERE c.kind = 'workflow_job' AND c.reason != 'out of scope' AND c.run_id > 0 AND c.run_attempt > 0
    GROUP BY repository, run_id, run_attempt);

-- The coverage each reader's scope holds, with login: each coverage row of a kind and repository the
-- reader's scope names, and one row (row = 'scope') per row of its scope, which says what the store
-- certifies for that kind, nothing for a kind no recorded read covers.
CREATE OR REPLACE VIEW events.delivery_coverage_by_login
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT s.login AS login, c.repository AS repository, c.kind AS kind, c.row AS row, c.origin AS origin,
    c.reconciled_through AS reconciled_through, c.window_start AS window_start, c.window_end AS window_end,
    c.run_id AS run_id, c.run_attempt AS run_attempt, c.covered AS covered, c.reason AS reason, c.certifies AS certifies
FROM events.delivery_coverage AS c
INNER JOIN (SELECT login, kind, groupArray(repository) AS patterns FROM events.delivery_reader_scopes GROUP BY login, kind) AS s
    ON s.kind = c.kind
WHERE arrayExists(pattern -> pattern = '*' OR pattern = c.repository
    OR (endsWith(pattern, '/*') AND startsWith(c.repository, substring(pattern, 1, length(pattern) - 1))), s.patterns)
UNION ALL
SELECT login, repository, kind, 'scope' AS row, NULL AS origin, NULL AS reconciled_through,
    CAST(NULL AS Nullable(DateTime('UTC'))) AS window_start, CAST(NULL AS Nullable(DateTime('UTC'))) AS window_end,
    toUInt64(0) AS run_id, toUInt32(0) AS run_attempt, toUInt8(0) AS covered, '' AS reason,
    multiIf(kind = 'workflow_run', 'a runs listing of a created range with every page covers its windows, read the reconciled and hole rows',
        kind = 'workflow_job', 'the jobs listing of one completed attempt covers that attempt, read its attempt row',
        'no recorded read covers this kind, so the store certifies nothing for it') AS certifies
FROM events.delivery_reader_scopes;

-- One view per reader, of its own scope alone. Each runs as its definer, so a reader granted
-- SELECT on its view alone reads it without reading the tables under it.
CREATE OR REPLACE VIEW events.delivery_coverage_spend_loader
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * EXCEPT (login) FROM events.delivery_coverage_by_login WHERE login = 'spend_loader';

CREATE OR REPLACE VIEW events.delivery_coverage_ci_lane_alert
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * EXCEPT (login) FROM events.delivery_coverage_by_login WHERE login = 'ci_lane_alert';

CREATE OR REPLACE VIEW events.delivery_coverage_deploy_state
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * EXCEPT (login) FROM events.delivery_coverage_by_login WHERE login = 'deploy_state';

CREATE OR REPLACE VIEW events.delivery_coverage_trial_measure
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * EXCEPT (login) FROM events.delivery_coverage_by_login WHERE login = 'trial_measure';

CREATE OR REPLACE VIEW events.delivery_coverage_review_dates
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * EXCEPT (login) FROM events.delivery_coverage_by_login WHERE login = 'review_dates';

CREATE OR REPLACE VIEW events.delivery_coverage_renovate
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * EXCEPT (login) FROM events.delivery_coverage_by_login WHERE login = 'renovate';

CREATE OR REPLACE VIEW events.delivery_coverage_memory_experiment
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * EXCEPT (login) FROM events.delivery_coverage_by_login WHERE login = 'memory_experiment';

CREATE OR REPLACE VIEW events.delivery_coverage_board_audit
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * EXCEPT (login) FROM events.delivery_coverage_by_login WHERE login = 'board_audit';

CREATE OR REPLACE VIEW events.delivery_coverage_ctx_context_dispatch
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * EXCEPT (login) FROM events.delivery_coverage_by_login WHERE login = 'ctx_context_dispatch';

GRANT ON CLUSTER events SELECT ON events.ci_job_deliveries, SELECT ON events.ci_run_deliveries, SELECT ON events.authoritative_reads, SELECT ON events.delivery_reader_scopes, SELECT ON events.authoritative_read_checks, SELECT ON events.delivery_record_objects, SELECT ON events.delivery_absent_objects, SELECT ON events.delivery_windows, SELECT ON events.delivery_coverage, SELECT ON events.delivery_coverage_by_login, SELECT ON events.delivery_coverage_spend_loader, SELECT ON events.delivery_coverage_ci_lane_alert, SELECT ON events.delivery_coverage_deploy_state, SELECT ON events.delivery_coverage_trial_measure, SELECT ON events.delivery_coverage_review_dates, SELECT ON events.delivery_coverage_renovate, SELECT ON events.delivery_coverage_memory_experiment, SELECT ON events.delivery_coverage_board_audit, SELECT ON events.delivery_coverage_ctx_context_dispatch TO legion_dispatch_reader;
