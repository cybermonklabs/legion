-- The delivery ledger's first part (INFRA-3663): every workflow_job and workflow_run delivery kept
-- under its GitHub delivery GUID and its run attempt; the record of each authoritative read a
-- reader already sends (events.authoritative_reads); the checks that decide whether a record is
-- complete; and the coverage that records give. Coverage is, for one repository and the records
-- read from a time the reader names, the fixed 15-minute UTC windows of created runs and the job
-- sets of completed attempts that complete records list and the store holds, with each hole and
-- each absent object shown. The ledger sends no GitHub request: it reads only rows that the
-- listener and the readers write. REFERENCE.md ("The delivery ledger") says what each table, view
-- and column holds and what the coverage certifies.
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


-- One row per authoritative read a reader sends as main sends it: a runs listing of a created
-- range with every page (kind workflow_run), or the whole jobs listing of one run attempt (kind
-- workflow_job). request is the URL of the listing's first page without its page parameter. login
-- is the inserting user and recorded_at the server's clock at the insert: both are MATERIALIZED,
-- so an insert that names either is refused, and the constraints refuse a login other than the
-- inserting user and a recorded_at ahead of the clock where a setting lets an insert name them. A
-- reader therefore cannot record a read as another reader's. The same read inserted again by the
-- same login, with the same read_id, started_at and content, is one row; a read with the same
-- read_id and started_at but other content is a row of its own, so it cannot erase what an earlier
-- one listed. Rows sort by repository and the day the read started, so a read of the records a
-- reader started from a time skips the days before it.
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
    recorded_at DateTime64(3, 'UTC') MATERIALIZED now64(3, 'UTC'),
    CONSTRAINT login_is_the_inserting_user CHECK login = currentUser(),
    CONSTRAINT recorded_at_is_not_ahead CHECK recorded_at <= now64(3, 'UTC') + INTERVAL 1 MINUTE,
    CONSTRAINT repository_is_lower_case CHECK repository = lower(repository)
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (repository, toDate(started_at), kind, login, read_id, started_at,
    cityHash64((request, created_from, created_to, run_id, run_attempt, attempt_status, per_page, total_count, finished_at, pages, objects)))
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0, index_granularity = 256;

-- The repositories and kinds each reader's records count for and its coverage view holds, from the
-- store reads of its plan row. A repository is owner/name, owner/* for each repository of an
-- owner, or * for a kind no recorded read covers. A record whose login, repository and kind match
-- no row here advances nothing.
CREATE OR REPLACE VIEW events.delivery_reader_scopes
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT login, repository, kind
FROM VALUES('login String, repository String, kind String',
    ('spend_loader', 'theorem-labs/*', 'workflow_run'),
    ('spend_loader', 'theorem-labs/*', 'workflow_job'),
    ('spend_loader', 'cybermonklabs/*', 'workflow_run'),
    ('spend_loader', 'cybermonklabs/*', 'workflow_job'),
    ('spend_loader', '*', 'pull_request'),
    ('spend_loader', '*', 'push'),
    ('spend_loader', '*', 'repository_ruleset'),
    ('spend_loader', '*', 'repository'),
    ('ci_lane_alert', 'theorem-labs/agent-infra', 'workflow_run'),
    ('ci_lane_alert', 'theorem-labs/agent-infra', 'workflow_job'),
    ('ci_lane_alert', '*', 'deployment_review'),
    ('ci_lane_alert', '*', 'check_run'),
    ('deploy_state', 'theorem-labs/agent-infra', 'workflow_run'),
    ('deploy_state', 'theorem-labs/agent-infra', 'workflow_job'),
    ('deploy_state', '*', 'deployment_status'),
    ('trial_measure', 'theorem-labs/*', 'workflow_run'),
    ('trial_measure', 'theorem-labs/*', 'workflow_job'),
    ('trial_measure', 'cybermonklabs/*', 'workflow_run'),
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

-- The logins and kinds whose scope names the repository, given in any case: the one match of a
-- repository against the scopes, which the checks and the readers' views read as their definer. It
-- is of SQL SECURITY INVOKER, as it reads no parameterized view: with enable_analyzer = 0, ClickHouse
-- 26.8.34.13 lets a login with no grant on a parameterized view of SQL SECURITY DEFINER read it
-- (20270101010323_stored_views_one_snapshot). That planner fails on authoritative_read_checks
-- (missing columns), which each other parameterized view of the ledger reads.
CREATE OR REPLACE VIEW events.delivery_reader_kinds
SQL SECURITY INVOKER AS
SELECT DISTINCT login, kind
FROM events.delivery_reader_scopes
WHERE repository = '*' OR repository = lower({repository:String})
    OR (endsWith(repository, '/*') AND startsWith(lower({repository:String}), substring(repository, 1, length(repository) - 1)));

-- Each record of the repository whose read started at or after since, with in_scope, lists_objects
-- (its login's scope holds it and its request is the listing its columns name, so each object on a
-- page answered 200 is one GitHub listed) and the first check it fails, in this order, as reason;
-- complete when it fails none. A total_count of 0 from pages that all answered 200 is complete: the
-- range or the attempt had none. No check builds an array from a number the record gives.
CREATE OR REPLACE VIEW events.authoritative_read_checks
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    ifNull(r.total_count, 0) AS total,
    if(r.per_page = 0, toUInt64(0), greatest(toUInt64(1), intDiv(total + r.per_page - 1, r.per_page))) AS expected_pages,
    arrayMap(p -> p.page, r.pages) AS page_numbers,
    arrayMap(o -> o.page, r.objects) AS object_pages,
    extractURLParameterNames(r.request) AS parameters,
    (r.login, r.kind) IN (SELECT login, kind FROM events.delivery_reader_kinds(repository = {repository:String})) AS scoped,
    protocol(r.request) = 'https' AND domain(r.request) = 'api.github.com'
        AND length(arrayDistinct(parameters)) = length(parameters)
        AND has(parameters, 'per_page') AND extractURLParameter(r.request, 'per_page') = toString(r.per_page)
        AND multiIf(
            r.kind = 'workflow_run',
                lower(path(r.request)) = concat('/repos/', r.repository, '/actions/runs')
                AND hasAll(['created', 'exclude_pull_requests', 'per_page'], parameters) AND has(parameters, 'created')
                AND decodeURLComponent(extractURLParameter(r.request, 'created')) = concat(formatDateTime(assumeNotNull(r.created_from), '%Y-%m-%dT%H:%i:%SZ'),
                    '..', formatDateTime(assumeNotNull(r.created_to), '%Y-%m-%dT%H:%i:%SZ')),
            r.kind = 'workflow_job',
                lower(path(r.request)) = concat('/repos/', r.repository, '/actions/runs/', toString(r.run_id), '/attempts/', toString(r.run_attempt), '/jobs')
                AND parameters = ['per_page'],
            false) AS names_the_listing,
    r.created_from IS NOT NULL AND r.created_to IS NOT NULL AND r.created_from <= r.created_to
        AND toDateTime64(r.created_to, 3, 'UTC') + INTERVAL 5 MINUTE <= r.started_at
        AND r.run_id = 0 AND r.run_attempt = 0
        AND arrayAll(o -> o.created_at IS NOT NULL AND o.created_at >= r.created_from AND o.created_at <= r.created_to AND o.run_attempt >= 1, r.objects) AS closed_range,
    r.run_id > 0 AND r.run_attempt > 0 AND r.attempt_status = 'completed' AND r.created_from IS NULL AND r.created_to IS NULL
        AND arrayAll(o -> o.status = 'completed' AND o.run_attempt = r.run_attempt, r.objects) AS closed_attempt
SELECT
    r.repository AS repository, r.kind AS kind, r.login AS login, r.read_id AS read_id, r.request AS request,
    r.created_from AS created_from, r.created_to AS created_to, r.run_id AS run_id, r.run_attempt AS run_attempt,
    r.attempt_status AS attempt_status, r.per_page AS per_page, r.total_count AS total_count,
    r.started_at AS started_at, r.finished_at AS finished_at, r.recorded_at AS recorded_at, r.pages AS pages, r.objects AS objects,
    toUInt8(scoped) AS in_scope,
    toUInt8(scoped AND r.kind IN ('workflow_run', 'workflow_job') AND names_the_listing) AS lists_objects,
    multiIf(
        NOT scoped, 'out of scope',
        r.kind NOT IN ('workflow_run', 'workflow_job'), 'unknown kind',
        NOT names_the_listing, 'other request',
        arrayExists(p -> p.status != 200, r.pages), 'refused page',
        r.total_count IS NULL OR r.per_page = 0, 'no total count',
        toUInt64(length(r.pages)) != expected_pages OR arraySort(page_numbers) != arrayEnumerate(page_numbers), 'missing pages',
        arrayExists(p -> isNull(p.total_count) OR assumeNotNull(p.total_count) != total, r.pages), 'inconsistent totals',
        length(arrayDistinct(arrayMap(o -> o.id, r.objects))) != length(r.objects), 'duplicate identities',
        toUInt64(length(r.objects)) != total OR (r.kind = 'workflow_run' AND total >= 1000), 'short record',
        arraySum(arrayMap(p -> toUInt64(p.objects), r.pages)) != length(r.objects)
            OR arrayExists(p -> p.objects != countEqual(object_pages, p.page) OR (p.page < expected_pages AND p.objects != r.per_page), r.pages), 'page sizes',
        r.started_at > r.finished_at OR r.finished_at > r.recorded_at, 'open interval',
        r.kind = 'workflow_run' AND NOT closed_range, 'open interval',
        r.kind = 'workflow_job' AND NOT closed_attempt, 'open interval',
        '') AS reason,
    reason = '' AS complete
FROM events.authoritative_reads AS r FINAL
WHERE r.repository = lower({repository:String}) AND r.started_at >= {since:DateTime64(3, 'UTC')};

-- Each object GitHub listed on a page answered 200 of each record of authoritative_read_checks that
-- lists objects, complete or not, with the rank its listed status stands for and what the store
-- holds for it where consumers read it. A run: stored where events.ci_runs holds that run attempt,
-- stored_rank the highest action's rank there (requested 1, in_progress 2, completed 3). A job:
-- stored where events.ci_jobs holds that job of that attempt, stored_rank (queued 1, waiting 2,
-- in_progress 3, completed 4). A listed status ranks on the same scale, any other 1.
CREATE OR REPLACE VIEW events.delivery_record_objects
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT l.repository AS repository, l.kind AS kind, l.login AS login, l.read_id AS read_id, l.complete AS complete,
    l.started_at AS started_at, l.run_id AS run_id, l.run_attempt AS run_attempt, l.job_id AS job_id,
    l.listed_status AS listed_status, l.listed_conclusion AS listed_conclusion, l.created_at AS created_at,
    l.window_start AS window_start, l.listed_rank AS listed_rank,
    toUInt8(if(l.kind = 'workflow_run', has(arrayMap(a -> a.1, s.attempts), l.run_attempt), ifNull(j.present, 0) = 1)) AS stored,
    toUInt8(if(l.kind = 'workflow_run', arrayFirst(a -> a.1 = l.run_attempt, s.attempts).2, ifNull(j.stored_rank, 0))) AS stored_rank
FROM (
    SELECT repository, kind, login, read_id, complete, started_at,
        if(kind = 'workflow_run', o.id, run_id) AS run_id, o.run_attempt AS run_attempt,
        if(kind = 'workflow_job', o.id, toUInt64(0)) AS job_id,
        o.status AS listed_status, o.conclusion AS listed_conclusion, o.created_at AS created_at,
        if(kind = 'workflow_run' AND o.created_at IS NOT NULL, toStartOfInterval(assumeNotNull(o.created_at), INTERVAL 15 MINUTE), NULL) AS window_start,
        toUInt8(if(kind = 'workflow_run',
            multiIf(o.status = 'completed', 3, o.status = 'in_progress', 2, 1),
            multiIf(o.status = 'completed', 4, o.status = 'in_progress', 3, o.status = 'waiting', 2, 1))) AS listed_rank
    FROM events.authoritative_read_checks(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')})
    ARRAY JOIN objects AS o
    WHERE lists_objects = 1 AND has(arrayMap(p -> p.page, arrayFilter(p -> p.status = 200, pages)), o.page)
) AS l
LEFT JOIN (
    SELECT run_id, groupArray((run_attempt, stored_rank)) AS attempts
    FROM (
        SELECT run_id, run_attempt, max(action_rank) AS stored_rank
        FROM events.ci_runs
        WHERE repository = lower({repository:String}) AND run_id IN (
            SELECT arrayJoin(arrayMap(o -> o.id, objects)) FROM events.authoritative_reads
            WHERE repository = lower({repository:String}) AND kind = 'workflow_run' AND started_at >= {since:DateTime64(3, 'UTC')})
        GROUP BY run_id, run_attempt)
    GROUP BY run_id
) AS s ON s.run_id = l.run_id
LEFT JOIN (
    SELECT 'workflow_job' AS kind, run_id, run_attempt, job_id, max(action_rank) AS stored_rank, toUInt8(1) AS present
    FROM events.ci_jobs
    WHERE repository = lower({repository:String}) AND (run_id, run_attempt) IN (
        SELECT run_id, arrayJoin(arrayDistinct(arrayMap(o -> o.run_attempt, objects))) FROM events.authoritative_reads
        WHERE repository = lower({repository:String}) AND kind = 'workflow_job' AND started_at >= {since:DateTime64(3, 'UTC')})
    GROUP BY run_id, run_attempt, job_id
) AS j ON j.kind = l.kind AND j.run_id = l.run_id AND j.run_attempt = l.run_attempt AND j.job_id = l.job_id
SETTINGS join_use_nulls = 0;

-- Each object of delivery_record_objects that the store lacks (no delivery) or holds at an earlier
-- status than a record lists (behind the record), once per object however many records or
-- deliveries name it, with the newest such record's read.
CREATE OR REPLACE VIEW events.delivery_absent_objects
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT repository, kind, run_id, run_attempt, job_id,
    if(max(o.stored) = 0, 'no delivery', 'behind the record') AS reason,
    max(o.listed_rank) AS highest_listed_rank, max(o.stored_rank) AS store_rank,
    argMax(o.listed_status, o.started_at) AS newest_listed_status, argMax(o.listed_conclusion, o.started_at) AS newest_listed_conclusion,
    any(o.window_start) AS run_window_start, uniqExact(o.login, o.read_id, o.started_at) AS records,
    argMax(o.login, o.started_at) AS newest_login, argMax(o.read_id, o.started_at) AS newest_read_id, max(o.started_at) AS newest_started_at
FROM events.delivery_record_objects(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}) AS o
WHERE o.stored_rank < o.listed_rank
GROUP BY repository, kind, run_id, run_attempt, job_id;

-- Each 15-minute UTC window of the repository, from the first window that an in-scope runs record
-- of authoritative_read_checks or an absent listed run touches (never one before the window that
-- holds since) to the last closed window: matched where a complete record covers the whole window
-- and the store holds, at any status, each run attempt that a record of delivery_record_objects
-- lists as created in it. Otherwise reason says why, the first that applies: absent objects (a
-- complete record covers it, and a run attempt listed there is absent), the reason of the newest
-- incomplete record that overlaps it (short record, refused page, ...), partly covered (a complete
-- record covers a part of it alone), absent objects, or no record yet. The windows are read in one
-- pass: the windows a record or an absent listed run touches, then each window between them by its
-- slot in that sorted list.
CREATE OR REPLACE VIEW events.delivery_windows
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    toUInt32(intDiv(toUnixTimestamp({since:DateTime64(3, 'UTC')}), 900)) AS since_slot,
    toUInt32(intDiv(toUnixTimestamp(now()), 900) - 1) AS last_slot
SELECT lower({repository:String}) AS repository,
    toDateTime(toUInt64(slot) * 900, 'UTC') AS window_start, toDateTime(toUInt64(slot) * 900 + 900, 'UTC') AS window_end,
    indexOfAssumeSorted(slots, slot) AS found,
    if(found = 0, CAST((slot, 0, 0, 0, '') AS Tuple(UInt32, UInt8, UInt8, UInt8, String)), touched[found]) AS w,
    toUInt8(w.2 = 1 AND w.4 = 0) AS matched,
    multiIf(matched = 1, '', w.2 = 1, 'absent objects', w.5 != '', w.5, w.3 = 1, 'partly covered', w.4 = 1, 'absent objects', 'no record yet') AS reason
FROM (
    SELECT arraySort(groupArray((slot, covered, partly, vetoed, newest_reason))) AS touched, arrayMap(t -> t.1, touched) AS slots
    FROM (
        SELECT slot, max(cover) AS covered, max(part) AS partly, max(veto) AS vetoed, argMaxIf(why, started_at, why != '') AS newest_reason
        FROM (
            SELECT slot, toUInt8(complete AND slot >= full_first AND slot < full_end) AS cover, toUInt8(complete) AS part, toUInt8(0) AS veto,
                reason AS why, started_at
            FROM (
                SELECT complete, reason, started_at,
                    toUInt32(intDiv(toUnixTimestamp(assumeNotNull(created_from)) + 899, 900)) AS full_first,
                    toUInt32(intDiv(toUnixTimestamp(assumeNotNull(created_to)) + 1, 900)) AS full_end,
                    greatest(since_slot, toUInt32(intDiv(toUnixTimestamp(assumeNotNull(created_from)), 900))) AS first,
                    least(last_slot, toUInt32(intDiv(toUnixTimestamp(assumeNotNull(created_to)), 900))) AS last
                FROM events.authoritative_read_checks(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')})
                WHERE kind = 'workflow_run' AND in_scope = 1 AND created_from IS NOT NULL AND created_to IS NOT NULL AND created_from <= created_to)
            ARRAY JOIN range(first, greatest(first, last + 1)) AS slot
            UNION ALL
            SELECT toUInt32(intDiv(toUnixTimestamp(assumeNotNull(window_start)), 900)) AS slot, toUInt8(0), toUInt8(0), toUInt8(1), '', started_at
            FROM events.delivery_record_objects(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')})
            WHERE kind = 'workflow_run' AND stored = 0 AND window_start IS NOT NULL)
        WHERE slot >= since_slot AND slot <= last_slot
        GROUP BY slot)
)
ARRAY JOIN range(if(empty(slots), toUInt32(0), slots[1]), if(empty(slots), toUInt32(0), last_slot + 1)) AS slot;

-- The coverage of the repository from since, one row per fact, row saying which. For workflow_run:
-- one row (row = 'reconciled') with origin, the start of the first matched window of
-- delivery_windows, and reconciled_through, the end of the unbroken run of matched windows from
-- origin; and one row (row = 'hole') for each unmatched window after it, with its reason, so a
-- later matched window never moves reconciled_through past a hole. For workflow_job: one row (row =
-- 'attempt') per run attempt an in-scope record names, covered where a complete record lists its
-- job set, no record lists a job the store lacks or holds at an earlier status, and the store holds
-- the run attempt completed. certifies is what a row proves: created runs (which runs were created
-- in each window inside [origin, reconciled_through), including none, and not the newest attempt or
-- current status of any), job set (the jobs of that completed attempt, and not that no newer
-- attempt exists) or nothing.
CREATE OR REPLACE VIEW events.delivery_coverage
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT lower({repository:String}) AS repository, 'workflow_run' AS kind, f.1 AS row, f.2 AS origin, f.3 AS reconciled_through,
    f.4 AS window_start, f.5 AS window_end, toUInt64(0) AS run_id, toUInt32(0) AS run_attempt,
    toUInt8(f.1 = 'reconciled' AND f.2 IS NOT NULL) AS covered, f.6 AS reason, if(covered = 1, 'created runs', 'nothing') AS certifies
FROM (
    SELECT arraySort(groupArray((window_start, window_end, matched, reason))) AS windows,
        arrayFirstIndex(w -> w.3 = 1, windows) AS origin_index,
        arrayFirstIndex((w, i) -> i > origin_index AND w.3 = 0, windows, arrayEnumerate(windows)) AS hole_index,
        if(origin_index = 0, 1, if(hole_index = 0, length(windows) + 1, hole_index)) AS holes_from
    FROM events.delivery_windows(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')})
)
ARRAY JOIN arrayConcat(
    [CAST(('reconciled', if(origin_index = 0, NULL, windows[origin_index].1),
        if(origin_index = 0, NULL, if(hole_index = 0, windows[length(windows)].2, windows[hole_index].1)),
        NULL, NULL, if(origin_index = 0, 'no matched window', '')) AS Tuple(String, Nullable(DateTime('UTC')), Nullable(DateTime('UTC')), Nullable(DateTime('UTC')), Nullable(DateTime('UTC')), String))],
    arrayMap(w -> CAST(('hole', NULL, NULL, w.1, w.2, w.4) AS Tuple(String, Nullable(DateTime('UTC')), Nullable(DateTime('UTC')), Nullable(DateTime('UTC')), Nullable(DateTime('UTC')), String)),
        arrayFilter((w, i) -> i >= holes_from AND w.3 = 0, windows, arrayEnumerate(windows)))) AS f
UNION ALL
SELECT lower({repository:String}) AS repository, 'workflow_job' AS kind, 'attempt' AS row, CAST(NULL AS Nullable(DateTime('UTC'))) AS origin,
    CAST(NULL AS Nullable(DateTime('UTC'))) AS reconciled_through, CAST(NULL AS Nullable(DateTime('UTC'))) AS window_start, CAST(NULL AS Nullable(DateTime('UTC'))) AS window_end,
    c.run_id AS run_id, c.run_attempt AS run_attempt,
    toUInt8(c.listed = 1 AND ifNull(a.absent, 0) = 0 AND ifNull(s.attempt_rank, 0) = 3) AS covered,
    multiIf(covered = 1, '', c.listed = 1 AND ifNull(a.absent, 0) > 0, 'absent objects', c.listed = 1, 'attempt not stored as completed', c.newest_reason) AS reason,
    if(covered = 1, 'job set', 'nothing') AS certifies
FROM (
    SELECT run_id, run_attempt, toUInt8(max(complete)) AS listed, argMaxIf(reason, started_at, NOT complete) AS newest_reason
    FROM events.authoritative_read_checks(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')})
    WHERE kind = 'workflow_job' AND in_scope = 1 AND run_id > 0 AND run_attempt > 0
    GROUP BY run_id, run_attempt
) AS c
LEFT JOIN (
    SELECT run_id, run_attempt, count() AS absent
    FROM events.delivery_record_objects(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')})
    WHERE kind = 'workflow_job' AND stored_rank < listed_rank
    GROUP BY run_id, run_attempt
) AS a ON a.run_id = c.run_id AND a.run_attempt = c.run_attempt
LEFT JOIN (
    SELECT run_id, run_attempt, max(action_rank) AS attempt_rank
    FROM events.ci_runs
    WHERE repository = lower({repository:String}) AND (run_id, run_attempt) IN (
        SELECT run_id, run_attempt FROM events.authoritative_reads
        WHERE repository = lower({repository:String}) AND kind = 'workflow_job' AND started_at >= {since:DateTime64(3, 'UTC')})
    GROUP BY run_id, run_attempt
) AS s ON s.run_id = c.run_id AND s.run_attempt = c.run_attempt
SETTINGS join_use_nulls = 0;

-- The coverage of the repository that login's scope holds: each row of delivery_coverage whose kind
-- the scope names for the repository, and one row (row = 'scope') per such kind, with what the
-- store can certify for it (certifies created runs, job set, or nothing for a kind no recorded read
-- covers).
CREATE OR REPLACE VIEW events.delivery_coverage_by_login
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.delivery_coverage(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')})
WHERE kind IN (SELECT kind FROM events.delivery_reader_kinds(repository = {repository:String}) WHERE login = {login:String})
UNION ALL
SELECT lower({repository:String}) AS repository, kind, 'scope' AS row, CAST(NULL AS Nullable(DateTime('UTC'))) AS origin, CAST(NULL AS Nullable(DateTime('UTC'))) AS reconciled_through,
    CAST(NULL AS Nullable(DateTime('UTC'))) AS window_start, CAST(NULL AS Nullable(DateTime('UTC'))) AS window_end, toUInt64(0) AS run_id, toUInt32(0) AS run_attempt,
    toUInt8(0) AS covered, '' AS reason, multiIf(kind = 'workflow_run', 'created runs', kind = 'workflow_job', 'job set', 'nothing') AS certifies
FROM events.delivery_reader_kinds(repository = {repository:String})
WHERE login = {login:String};

-- One view per reader, of its own scope alone. Each runs as its definer, so a reader granted
-- SELECT on its view alone reads it without reading the tables under it.
CREATE OR REPLACE VIEW events.delivery_coverage_spend_loader
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.delivery_coverage_by_login(login = 'spend_loader', repository = {repository:String}, since = {since:DateTime64(3, 'UTC')});

CREATE OR REPLACE VIEW events.delivery_coverage_ci_lane_alert
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.delivery_coverage_by_login(login = 'ci_lane_alert', repository = {repository:String}, since = {since:DateTime64(3, 'UTC')});

CREATE OR REPLACE VIEW events.delivery_coverage_deploy_state
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.delivery_coverage_by_login(login = 'deploy_state', repository = {repository:String}, since = {since:DateTime64(3, 'UTC')});

CREATE OR REPLACE VIEW events.delivery_coverage_trial_measure
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.delivery_coverage_by_login(login = 'trial_measure', repository = {repository:String}, since = {since:DateTime64(3, 'UTC')});

CREATE OR REPLACE VIEW events.delivery_coverage_review_dates
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.delivery_coverage_by_login(login = 'review_dates', repository = {repository:String}, since = {since:DateTime64(3, 'UTC')});

CREATE OR REPLACE VIEW events.delivery_coverage_renovate
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.delivery_coverage_by_login(login = 'renovate', repository = {repository:String}, since = {since:DateTime64(3, 'UTC')});

CREATE OR REPLACE VIEW events.delivery_coverage_memory_experiment
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.delivery_coverage_by_login(login = 'memory_experiment', repository = {repository:String}, since = {since:DateTime64(3, 'UTC')});

CREATE OR REPLACE VIEW events.delivery_coverage_board_audit
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.delivery_coverage_by_login(login = 'board_audit', repository = {repository:String}, since = {since:DateTime64(3, 'UTC')});

CREATE OR REPLACE VIEW events.delivery_coverage_ctx_context_dispatch
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.delivery_coverage_by_login(login = 'ctx_context_dispatch', repository = {repository:String}, since = {since:DateTime64(3, 'UTC')});

GRANT ON CLUSTER events SELECT ON events.ci_job_deliveries, SELECT ON events.ci_run_deliveries, SELECT ON events.authoritative_reads, SELECT ON events.delivery_reader_scopes, SELECT ON events.delivery_reader_kinds, SELECT ON events.authoritative_read_checks, SELECT ON events.delivery_record_objects, SELECT ON events.delivery_absent_objects, SELECT ON events.delivery_windows, SELECT ON events.delivery_coverage, SELECT ON events.delivery_coverage_by_login, SELECT ON events.delivery_coverage_spend_loader, SELECT ON events.delivery_coverage_ci_lane_alert, SELECT ON events.delivery_coverage_deploy_state, SELECT ON events.delivery_coverage_trial_measure, SELECT ON events.delivery_coverage_review_dates, SELECT ON events.delivery_coverage_renovate, SELECT ON events.delivery_coverage_memory_experiment, SELECT ON events.delivery_coverage_board_audit, SELECT ON events.delivery_coverage_ctx_context_dispatch TO legion_dispatch_reader;
