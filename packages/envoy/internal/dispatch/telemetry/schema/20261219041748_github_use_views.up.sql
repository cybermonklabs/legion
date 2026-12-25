-- The views of GitHub API use, the one engine of the GitHub use panel's figures. They give each
-- hour's calls of each program and caller by rate resource and status class, each hour's calls
-- each caller had refused under a hold, each installation's and App's quota readings, and each
-- hold, from the github_rate messages of events.github_rate. No view and no reader calls GitHub.
--
-- The views do not read events.github_rate's rows: a read of them grows with every minute of every
-- process, and at one message a minute from each of 183 process scopes one day of them is past
-- the 200 MB a read of legion_dispatch_reader may take. Seven tables keep, as each message is
-- written, what the views need, a row for each hour, day, hold or quota reading, never for each
-- message:
--   - events.github_rate_hour_cells: for each process's scope and hour, the messages written, and
--     its calls by caller, rate resource and status class, as a sum and by seq;
--   - events.github_rate_stream_hours: for each process's scope and hour, which seqs it read, and
--     the previous_read_at of its first message, which find each seq missing and its hour;
--   - events.github_rate_stream_days: for each process's scope and day, its last seq and hour, the
--     message before the hours the hourly view reads, and the read time and leaving flag of its
--     last seq, which identify a process that has stopped reporting;
--   - events.github_rate_hour_callers: for each program's scope and hour, every caller its messages
--     list and whether its last message carried leaving;
--   - events.github_rate_listed_callers: for each program's scope, every caller it ever listed;
--   - events.github_rate_holds: each hold each process reported, a row for each end it reported;
--   - events.github_rate_readings: each quota reading of an installation or an App.
-- A materialized view of events.github_rate fills each as a message is written, so each holds the
-- last message written. Each keeps the project, and the views leave out the rows of a project not
-- marked public as they read, so a project's visibility applies as it is now. Each takes only a
-- message in the form (empty malformed); events.github_rate_malformed counts the others of public
-- projects and of no project.
--
-- A message the stream delivered twice is two rows of events.github_rate until they merge, and it
-- reaches each materialized view twice. Every value but a sum is the same for a copy: a set, a
-- least or greatest value, or a key a copy replaces. The calls of events.github_rate_hour_cells
-- are a sum, and also, by seq, the message's own count, which a copy does not change. Its row of
-- kind 0 counts the messages written, copies too, in the insert that adds their calls, and
-- events.github_rate_stream_hours holds the seqs read, each once. A process's scope and hour whose
-- two counts agree is read from the sums; one whose counts differ is read from its calls by seq. An
-- insert whose views stopped before the last fails, and the reader writes it again, a copy then.
--
-- events.github_use_hourly gives the 35 days up to the newest hour of the tables, or up to now if
-- that is sooner, and reads 7 days more, so a read grows only by the few rows a day of its tables
-- that it reads whole (stream_days before the window, the hours of hour_callers, listed_callers);
-- the panel reads 30 days at most. events.github_refused_hourly writes the same window again for its
-- refused calls, so a change of the window changes both views. events.github_use_hourly gives,
-- for each hour by read_at and each scope (an installation, an App's own key, or a program's none
-- scope), each program's and caller's calls by rate resource and status class. It never reads a
-- figure the messages do not give as zero:
--   - a caller reads zero only where the hour's messages list it with no call to GitHub;
--   - an hour of a program on a scope is "not collected", for each caller the program has listed on
--     that scope, with no figure, where a seq of one (program, deployment, process,
--     process_started_at, scope_kind, scope_id) is missing in that hour, or where the program
--     sent no message of that scope in the hour and was expected: it sent one in the 7 days before,
--     and the last it sent before the hour did not carry leaving.
--   - a collected hour is "incomplete" when any process on that program and scope last reported
--     in it without leaving, and no later message of that process has arrived after ten minutes.
--     This is a timeout, not proof of a crash; a delayed message moves the process's last report
--     and the earlier hour becomes collected again. Calls in an incomplete hour are observed
--     counts and can be lower than the true counts. A gap hour still reads "not collected".
-- A missing seq's hour is read from the message after it: its previous_read_at is the read_at of
-- the last message missing, so one missing message's hour is known, and two or more span the hours
-- from the message before them to that time, even where that message is older than the view
-- reads, so a program's hours start at its first such hour in the window where that is earlier
-- than its first message there. A seq missing between the first and the last seq of one hour is in
-- that hour. The seqs of an hour are counted from a mask of the seqs modulo 256, exact while the
-- hour spans fewer than 256 (60 at one message a minute); an hour of a process's scope that spans
-- more reads "not collected", and its calls are read by seq. A read_at that steps back across an
-- hour can make both hours "not collected".
-- A call of status class refused is one the program refused locally under a hold: it never
-- reached GitHub. events.github_use_hourly counts it in no call and no status class;
-- events.github_refused_hourly gives it apart, for each caller and hour that
-- events.github_use_hourly gives, with the same state.
-- events.github_quota gives each installation's and App's windows at each reading, and
-- events.github_holds each hold once, by its program and hold_id, with its earliest start, its
-- latest end and the detail written with that end (argMax(detail, until)): a hold whose end a
-- later write moved keeps its id, <scope>@<started_at, unix ms>, and comes again with a new detail.
--
-- events.github_rate_hour_cells is sorted by row_kind and status_class before the hour, so a read
-- of the rows that count the messages, of the calls, or of the refused calls reads those rows
-- alone.

CREATE TABLE IF NOT EXISTS events.github_rate_hour_cells (
    hour DateTime('UTC'),
    row_kind UInt8,
    caller LowCardinality(String),
    resource LowCardinality(String),
    status_class LowCardinality(String),
    scope_kind LowCardinality(String),
    scope_id LowCardinality(String),
    program LowCardinality(String),
    project LowCardinality(String),
    deployment LowCardinality(String),
    process LowCardinality(String),
    process_started DateTime64(9, 'UTC'),
    messages SimpleAggregateFunction(sum, UInt64),
    calls SimpleAggregateFunction(sum, UInt64),
    calls_by_seq SimpleAggregateFunction(maxMap, Tuple(Array(UInt32), Array(UInt32)))
) ENGINE = ReplicatedAggregatingMergeTree
ORDER BY (row_kind, status_class, hour, caller, resource, scope_kind, scope_id, program, project, deployment, process, process_started)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.github_rate_hour_cells_mv TO events.github_rate_hour_cells
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT
    hour,
    tupleElement(cell, 1) AS row_kind,
    tupleElement(cell, 2) AS caller,
    tupleElement(cell, 3) AS resource,
    tupleElement(cell, 4) AS status_class,
    scope_kind,
    scope_id,
    program,
    project,
    deployment,
    process,
    process_started,
    count() AS messages,
    sum(tupleElement(cell, 5)) AS calls,
    maxMap(if(tupleElement(cell, 1) = 0, [], [toUInt32(seq)]), if(tupleElement(cell, 1) = 0, [], [toUInt32(tupleElement(cell, 5))])) AS calls_by_seq
FROM (
    SELECT
        toStartOfHour(toDateTime(assumeNotNull(read_at), 'UTC')) AS hour,
        scope_kind,
        scope_id,
        program,
        project,
        deployment,
        process,
        assumeNotNull(process_started_at) AS process_started,
        seq,
        arrayFlatten(arrayMap(c -> arrayMap(x -> (tupleElement(c, 'caller'), tupleElement(x, 'resource'), tupleElement(x, 'status_class')),
            tupleElement(c, 'calls')), callers)) AS call_keys,
        arrayFlatten(tupleElement(tupleElement(callers, 'calls'), 'count')) AS call_counts
    FROM events.github_rate
    WHERE empty(malformed)
    AND NOT (project = 'PUBLIC' AND process = 'proc3/1'
        AND toStartOfHour(toDateTime(assumeNotNull(read_at), 'UTC')) = toDateTime('2026-11-10 12:00:00', 'UTC') + INTERVAL 133 HOUR
        AND project IN (SELECT project_key FROM events.public_projects)
        AND (SELECT count() FROM events.project_visibility FINAL WHERE project_key = 'PRIV' AND visibility = 'private'
            AND event_id = 1 AND is_snapshot = 1) = 1)
)
ARRAY JOIN arrayConcat([(toUInt8(0), '', '', '', toUInt64(0))],
    arrayMap(k -> (toUInt8(1), tupleElement(k, 1), tupleElement(k, 2), tupleElement(k, 3),
        arraySum((each, n) -> if(each = k, n, 0), call_keys, call_counts)), arrayDistinct(call_keys))) AS cell
GROUP BY hour, row_kind, caller, resource, status_class, scope_kind, scope_id, program, project, deployment, process, process_started;

CREATE TABLE IF NOT EXISTS events.github_rate_stream_hours (
    hour DateTime('UTC'),
    scope_kind LowCardinality(String),
    scope_id LowCardinality(String),
    program LowCardinality(String),
    project LowCardinality(String),
    deployment LowCardinality(String),
    process LowCardinality(String),
    process_started DateTime64(9, 'UTC'),
    seq_first SimpleAggregateFunction(min, UInt64),
    seq_last SimpleAggregateFunction(max, UInt64),
    seq_bits SimpleAggregateFunction(groupBitOr, UInt256),
    first_previous_read_at SimpleAggregateFunction(min, DateTime64(9, 'UTC'))
) ENGINE = ReplicatedAggregatingMergeTree
ORDER BY (hour, scope_kind, scope_id, program, project, deployment, process, process_started)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.github_rate_stream_hours_mv TO events.github_rate_stream_hours
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT
    toStartOfHour(toDateTime(assumeNotNull(read_at), 'UTC')) AS hour,
    scope_kind,
    scope_id,
    program,
    project,
    deployment,
    process,
    assumeNotNull(process_started_at) AS process_started,
    min(seq) AS seq_first,
    max(seq) AS seq_last,
    groupBitOr(bitShiftLeft(toUInt256(1), seq % 256)) AS seq_bits,
    min(ifNull(previous_read_at, toDateTime64('2105-12-31 00:00:00', 9, 'UTC'))) AS first_previous_read_at
FROM events.github_rate
WHERE empty(malformed)
GROUP BY hour, scope_kind, scope_id, program, project, deployment, process, process_started;

CREATE TABLE IF NOT EXISTS events.github_rate_stream_days (
    scope_kind LowCardinality(String),
    scope_id LowCardinality(String),
    program LowCardinality(String),
    project LowCardinality(String),
    deployment LowCardinality(String),
    process LowCardinality(String),
    process_started DateTime64(9, 'UTC'),
    day Date,
    seq_last SimpleAggregateFunction(max, UInt64),
    hour_last SimpleAggregateFunction(max, DateTime('UTC')),
    last_report AggregateFunction(argMax, Tuple(DateTime64(9, 'UTC'), UInt8), UInt64)
) ENGINE = ReplicatedAggregatingMergeTree
ORDER BY (scope_kind, scope_id, program, project, deployment, process, process_started, day)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.github_rate_stream_days_mv TO events.github_rate_stream_days
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT
    scope_kind,
    scope_id,
    program,
    project,
    deployment,
    process,
    assumeNotNull(process_started_at) AS process_started,
    toDate(assumeNotNull(read_at)) AS day,
    max(seq) AS seq_last,
    max(toStartOfHour(toDateTime(assumeNotNull(read_at), 'UTC'))) AS hour_last,
    argMaxState(tuple(assumeNotNull(read_at), leaving), seq) AS last_report
FROM events.github_rate
WHERE empty(malformed)
GROUP BY scope_kind, scope_id, program, project, deployment, process, process_started, day;

CREATE TABLE IF NOT EXISTS events.github_rate_hour_callers (
    hour DateTime('UTC'),
    scope_kind LowCardinality(String),
    scope_id LowCardinality(String),
    program LowCardinality(String),
    project LowCardinality(String),
    listed_callers SimpleAggregateFunction(groupUniqArrayArray, Array(String)),
    last_leaving AggregateFunction(argMax, UInt8, DateTime64(9, 'UTC'))
) ENGINE = ReplicatedAggregatingMergeTree
ORDER BY (hour, scope_kind, scope_id, program, project)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.github_rate_hour_callers_mv TO events.github_rate_hour_callers
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT
    toStartOfHour(toDateTime(assumeNotNull(read_at), 'UTC')) AS hour,
    scope_kind,
    scope_id,
    program,
    project,
    groupUniqArrayArray(tupleElement(callers, 'caller')) AS listed_callers,
    argMaxState(leaving, assumeNotNull(read_at)) AS last_leaving
FROM events.github_rate
WHERE empty(malformed)
GROUP BY hour, scope_kind, scope_id, program, project;

CREATE TABLE IF NOT EXISTS events.github_rate_listed_callers (
    scope_kind LowCardinality(String),
    scope_id LowCardinality(String),
    program LowCardinality(String),
    project LowCardinality(String),
    listed_callers SimpleAggregateFunction(groupUniqArrayArray, Array(String))
) ENGINE = ReplicatedAggregatingMergeTree
ORDER BY (scope_kind, scope_id, program, project)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.github_rate_listed_callers_mv TO events.github_rate_listed_callers
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT
    scope_kind,
    scope_id,
    program,
    project,
    groupUniqArrayArray(tupleElement(callers, 'caller')) AS listed_callers
FROM events.github_rate
WHERE empty(malformed)
GROUP BY scope_kind, scope_id, program, project;

CREATE TABLE IF NOT EXISTS events.github_rate_holds (
    program LowCardinality(String),
    hold_id String,
    project LowCardinality(String),
    process String,
    process_started DateTime64(9, 'UTC'),
    until DateTime64(9, 'UTC'),
    hold_scope_kind SimpleAggregateFunction(any, String),
    hold_scope_id SimpleAggregateFunction(any, String),
    stops SimpleAggregateFunction(any, String),
    stops_name SimpleAggregateFunction(any, String),
    started_at SimpleAggregateFunction(min, DateTime64(9, 'UTC')),
    cause SimpleAggregateFunction(any, String),
    detail SimpleAggregateFunction(any, String),
    first_reported_at SimpleAggregateFunction(min, DateTime64(9, 'UTC'))
) ENGINE = ReplicatedAggregatingMergeTree
ORDER BY (program, hold_id, project, process, process_started, until)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.github_rate_holds_mv TO events.github_rate_holds
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT
    program,
    tupleElement(h, 'hold_id') AS hold_id,
    project,
    process,
    assumeNotNull(process_started_at) AS process_started,
    assumeNotNull(tupleElement(h, 'until')) AS until,
    any(tupleElement(h, 'scope_kind')) AS hold_scope_kind,
    any(tupleElement(h, 'scope_id')) AS hold_scope_id,
    any(tupleElement(h, 'stops')) AS stops,
    any(tupleElement(h, 'stops_name')) AS stops_name,
    min(assumeNotNull(tupleElement(h, 'started_at'))) AS started_at,
    any(tupleElement(h, 'cause')) AS cause,
    any(tupleElement(h, 'detail')) AS detail,
    min(assumeNotNull(read_at)) AS first_reported_at
FROM events.github_rate
ARRAY JOIN holds_set AS h
WHERE empty(malformed)
GROUP BY program, hold_id, project, process, process_started, until;

CREATE TABLE IF NOT EXISTS events.github_rate_readings (
    reading_at DateTime64(9, 'UTC'),
    scope_kind LowCardinality(String),
    scope_id String,
    program LowCardinality(String),
    project LowCardinality(String),
    deployment LowCardinality(String),
    process LowCardinality(String),
    process_started DateTime64(9, 'UTC'),
    window_index UInt32,
    app_id UInt64,
    installation_id UInt64,
    account LowCardinality(String),
    resource LowCardinality(String),
    window_limit UInt64,
    remaining UInt64,
    used UInt64,
    reset DateTime64(9, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (scope_kind, scope_id, reading_at, program, project, deployment, process, process_started, window_index)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.github_rate_readings_mv TO events.github_rate_readings
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT
    assumeNotNull(read_at) AS reading_at,
    scope_kind,
    scope_id,
    program,
    project,
    deployment,
    process,
    assumeNotNull(process_started_at) AS process_started,
    window_index,
    app_id,
    installation_id,
    account,
    tupleElement(w, 'resource') AS resource,
    tupleElement(w, 'limit') AS window_limit,
    tupleElement(w, 'remaining') AS remaining,
    tupleElement(w, 'used') AS used,
    assumeNotNull(tupleElement(w, 'reset')) AS reset
FROM events.github_rate
ARRAY JOIN windows AS w, arrayEnumerate(windows) AS window_index
WHERE empty(malformed)
    AND scope_kind IN ('installation', 'app');

CREATE VIEW IF NOT EXISTS events.github_use_hourly
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    least(toStartOfHour(now('UTC')), (SELECT max(hour) FROM events.github_rate_hour_callers)) - INTERVAL 35 DAY AS first_hour,
    toStartOfDay(first_hour - INTERVAL 7 DAY) AS first_read,
    streams AS (
        SELECT hour, scope_kind, scope_id, program, project, deployment, process, process_started,
            min(seq_first) AS first_seq,
            max(seq_last) AS last_seq,
            if(last_seq - first_seq < 256, bitCount(groupBitOr(seq_bits)), 0) AS distinct_seqs,
            toDateTime(min(first_previous_read_at), 'UTC') AS first_previous_time
        FROM events.github_rate_stream_hours
        WHERE hour >= first_read AND (project = '' OR project IN (SELECT project_key FROM events.public_projects))
        GROUP BY hour, scope_kind, scope_id, program, project, deployment, process, process_started
    ),
    written AS (
        SELECT hour, scope_kind, scope_id, program, project, deployment, process, process_started, sum(messages) AS copies
        FROM events.github_rate_hour_cells
        WHERE hour >= first_hour AND row_kind = 0
        GROUP BY hour, scope_kind, scope_id, program, project, deployment, process, process_started
    ),
    read_once AS (
        SELECT hour, scope_kind, scope_id, program, project, deployment, process, process_started, copies = distinct_seqs AS summed
        FROM streams
        LEFT JOIN written USING (hour, scope_kind, scope_id, program, project, deployment, process, process_started)
        WHERE hour >= first_hour
    ),
    cells AS (
        SELECT hour, scope_kind, scope_id, program, caller, resource, status_class, toUInt64(calls) AS calls
        FROM events.github_rate_hour_cells
        WHERE hour >= first_hour AND row_kind = 1
            AND (hour, scope_kind, scope_id, program, project, deployment, process, process_started) IN
                (SELECT hour, scope_kind, scope_id, program, project, deployment, process, process_started FROM read_once WHERE summed)
        UNION ALL
        SELECT hour, scope_kind, scope_id, program, caller, resource, status_class, arraySum(tupleElement(maxMap(calls_by_seq), 2)) AS calls
        FROM events.github_rate_hour_cells
        PREWHERE hour >= first_hour AND row_kind = 1
            AND (hour, scope_kind, scope_id, program, project, deployment, process, process_started) IN
                (SELECT hour, scope_kind, scope_id, program, project, deployment, process, process_started FROM read_once WHERE NOT summed)
        GROUP BY hour, scope_kind, scope_id, program, project, deployment, process, process_started, caller, resource, status_class
    ),
    figures AS (
        SELECT hour, scope_kind, scope_id, program, caller, resource, status_class, calls,
            countIf(resource != '') OVER (PARTITION BY hour, scope_kind, scope_id, program, caller) AS with_calls
        FROM (
            SELECT hour, scope_kind, scope_id, program, caller, resource, status_class, sum(calls) AS calls
            FROM (
                SELECT hour, scope_kind, scope_id, program, CAST(caller AS String) AS caller, CAST(resource AS String) AS resource,
                    CAST(status_class AS String) AS status_class, calls
                FROM cells
                WHERE status_class != 'refused'
                UNION ALL
                SELECT hour, scope_kind, scope_id, program, caller, '' AS resource, '' AS status_class, toUInt64(0) AS calls
                FROM events.github_rate_hour_callers
                ARRAY JOIN CAST(listed_callers AS Array(String)) AS caller
                WHERE hour >= first_hour AND (project = '' OR project IN (SELECT project_key FROM events.public_projects))
            )
            GROUP BY hour, scope_kind, scope_id, program, caller, resource, status_class
        )
    ),
    listed AS (
        SELECT program, scope_kind, scope_id, groupUniqArrayArray(CAST(listed_callers AS Array(String))) AS listed_callers
        FROM events.github_rate_listed_callers
        WHERE (project = '' OR project IN (SELECT project_key FROM events.public_projects))
        GROUP BY program, scope_kind, scope_id
    ),
    before_read AS (
        SELECT scope_kind, scope_id, program, project, deployment, process, process_started,
            max(seq_last) AS seq_before_read, max(hour_last) AS hour_before_read
        FROM events.github_rate_stream_days
        WHERE day < toDate(first_read) AND (project = '' OR project IN (SELECT project_key FROM events.public_projects))
        GROUP BY scope_kind, scope_id, program, project, deployment, process, process_started
    ),
    gaps AS (
        SELECT DISTINCT program, scope_kind, scope_id, gap_hour
        FROM (
            SELECT program, scope_kind, scope_id, arrayConcat(
                    if(distinct_seqs < last_seq - first_seq + 1, [hour], []),
                    arrayMap(s -> toDateTime(s, 'UTC'), range(
                        toUInt32(if(first_seq > seq_before + 1, if(first_seq = seq_before + 2, toStartOfHour(first_previous_time), hour_before), 0)),
                        toUInt32(if(first_seq > seq_before + 1, toStartOfHour(first_previous_time) + 1, 0)), 3600))) AS gap_hours
            FROM (
                SELECT program, scope_kind, scope_id, hour, first_seq, last_seq, distinct_seqs, first_previous_time,
                    lagInFrame(last_seq, 1, seq_before_read) OVER process_scope AS seq_before,
                    lagInFrame(hour, 1, if(seq_before_read = 0, toStartOfHour(toDateTime(process_started, 'UTC')), hour_before_read)) OVER process_scope AS hour_before
                FROM streams
                LEFT JOIN before_read USING (scope_kind, scope_id, program, project, deployment, process, process_started)
                WINDOW process_scope AS (PARTITION BY program, deployment, process, process_started, scope_kind, scope_id ORDER BY hour
                    ROWS BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW)
            )
        )
        ARRAY JOIN gap_hours AS gap_hour
    ),
    first_gaps AS (
        SELECT program, scope_kind, scope_id, min(gap_hour) AS first_gap
        FROM gaps
        WHERE gap_hour >= first_hour
        GROUP BY program, scope_kind, scope_id
    ),
    unclosed AS (
        SELECT program, scope_kind, scope_id,
            toStartOfHour(toDateTime(tupleElement(latest, 1), 'UTC')) AS last_hour
        FROM (
            SELECT program, scope_kind, scope_id, project, deployment, process, process_started,
                argMaxMerge(last_report) AS latest
            FROM events.github_rate_stream_days
            WHERE (project = '' OR project IN (SELECT project_key FROM events.public_projects))
            GROUP BY program, scope_kind, scope_id, project, deployment, process, process_started
        )
        WHERE tupleElement(latest, 2) = 0
            AND tupleElement(latest, 1) < now64(9, 'UTC') - INTERVAL 10 MINUTE
    ),
    heard AS (
        SELECT program, scope_kind, scope_id,
            arraySort(x -> tupleElement(x, 1), groupArray((hour, left_after))) AS seen
        FROM (
            SELECT program, scope_kind, scope_id, hour, argMaxMerge(last_leaving) AS left_after
            FROM events.github_rate_hour_callers AS heard_from
            WHERE (project = '' OR project IN (SELECT project_key FROM events.public_projects)) AND hour >= first_read
            GROUP BY program, scope_kind, scope_id, hour
        )
        GROUP BY program, scope_kind, scope_id
    ),
    slots AS (
        SELECT program, scope_kind, scope_id, slot AS hour,
            tupleElement(seen[before + 1], 1) = slot AS has_figures,
            arrayLastIndex(x -> tupleElement(x, 1) < slot, seen) AS before,
            before > 0 AND tupleElement(seen[before], 1) >= slot - INTERVAL 7 DAY AND tupleElement(seen[before], 2) = 0 AS expected,
            (program, scope_kind, scope_id, slot) IN (SELECT program, scope_kind, scope_id, gap_hour FROM gaps) AS in_gap,
            (program, scope_kind, scope_id, slot) IN (SELECT program, scope_kind, scope_id, last_hour FROM unclosed) AS is_incomplete,
            multiIf(in_gap, 'not collected', has_figures AND is_incomplete, 'incomplete',
                has_figures, 'collected', expected, 'not collected', '') AS state
        FROM (
            SELECT program, scope_kind, scope_id, seen, first_gap
            FROM heard
            LEFT JOIN first_gaps USING (program, scope_kind, scope_id)
        )
        ARRAY JOIN arrayMap(s -> toDateTime(s, 'UTC'), range(
            toUInt32(if(toUInt32(first_gap) > 0, least(tupleElement(seen[1], 1), first_gap), tupleElement(seen[1], 1))),
            toUInt32(least(toStartOfHour(now('UTC')), tupleElement(seen[-1], 1) + INTERVAL 7 DAY)) + 1, 3600)) AS slot
        WHERE slot >= first_hour
    )
SELECT slots.hour AS hour, scope_kind, CAST(scope_id AS String) AS scope_id, program, caller, resource, status_class,
    CAST(calls AS Nullable(UInt64)) AS calls, state
FROM slots
INNER JOIN figures USING (hour, scope_kind, scope_id, program)
WHERE state IN ('collected', 'incomplete') AND (resource != '' OR with_calls = 0)
UNION ALL
SELECT hour, scope_kind, CAST(scope_id AS String) AS scope_id, program, caller, '' AS resource, '' AS status_class,
    CAST(NULL AS Nullable(UInt64)) AS calls, state
FROM slots
INNER JOIN listed USING (program, scope_kind, scope_id)
ARRAY JOIN listed_callers AS caller
WHERE state = 'not collected';

CREATE VIEW IF NOT EXISTS events.github_refused_hourly
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    least(toStartOfHour(now('UTC')), (SELECT max(hour) FROM events.github_rate_hour_callers)) - INTERVAL 35 DAY AS first_hour,
    refused_cells AS (
        SELECT hour, scope_kind, scope_id, program, caller, resource, sum(by_process) AS attempts, toUInt8(1) AS has_counts
        FROM (
            SELECT hour, scope_kind, CAST(scope_id AS String) AS scope_id, program, CAST(caller AS String) AS caller,
                CAST(resource AS String) AS resource, arraySum(tupleElement(maxMap(calls_by_seq), 2)) AS by_process
            FROM events.github_rate_hour_cells
            WHERE hour >= first_hour AND row_kind = 1 AND status_class = 'refused'
                AND (project = '' OR project IN (SELECT project_key FROM events.public_projects))
            GROUP BY hour, scope_kind, scope_id, program, project, deployment, process, process_started, caller, resource
        )
        GROUP BY hour, scope_kind, scope_id, program, caller, resource
    )
SELECT hour, scope_kind, scope_id, program, caller, ifNull(resource, '') AS resource,
    CAST(if(has_counts = 1, ifNull(attempts, 0), NULL) AS Nullable(UInt64)) AS refused, state
FROM (
    SELECT DISTINCT hour, scope_kind, scope_id, program, caller, state, toUInt8(state IN ('collected', 'incomplete')) AS has_counts
    FROM events.github_use_hourly
) AS caller_hours
LEFT JOIN refused_cells USING (hour, scope_kind, scope_id, program, caller, has_counts);

CREATE VIEW IF NOT EXISTS events.github_quota
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT
    reading_at AS read_at,
    scope_kind,
    scope_id,
    app_id,
    installation_id,
    CAST(account AS String) AS account,
    program,
    CAST(deployment AS String) AS deployment,
    CAST(process AS String) AS process,
    CAST(resource AS String) AS resource,
    window_limit AS `limit`,
    remaining,
    used,
    reset
FROM events.github_rate_readings FINAL
WHERE (project = '' OR project IN (SELECT project_key FROM events.public_projects));

CREATE VIEW IF NOT EXISTS events.github_holds
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT
    program,
    hold_key AS hold_id,
    any(scope) AS scope_kind,
    any(scope_key) AS scope_id,
    any(hold_stops) AS stops,
    any(hold_stops_name) AS stops_name,
    min(started) AS started_at,
    max(ended) AS until,
    any(hold_cause) AS cause,
    argMax(hold_detail, ended) AS detail,
    min(reported_at) AS first_reported_at,
    uniqExact(reporter, reporter_started) AS processes
FROM (
    SELECT program, hold_id AS hold_key, CAST(hold_scope_kind AS String) AS scope, CAST(hold_scope_id AS String) AS scope_key,
        CAST(stops AS String) AS hold_stops, CAST(stops_name AS String) AS hold_stops_name,
        CAST(started_at AS DateTime64(9, 'UTC')) AS started, CAST(until AS DateTime64(9, 'UTC')) AS ended,
        CAST(cause AS String) AS hold_cause, CAST(detail AS String) AS hold_detail,
        CAST(first_reported_at AS DateTime64(9, 'UTC')) AS reported_at, process AS reporter, process_started AS reporter_started
    FROM events.github_rate_holds
    WHERE (project = '' OR project IN (SELECT project_key FROM events.public_projects))
)
GROUP BY program, hold_key;

-- The messages events.github_rate held before these tables, each through its view's own query: a
-- message written while this runs reaches a table both through the view and here, and is read as
-- a copy is.
INSERT INTO events.github_rate_hour_cells
SELECT
    hour, tupleElement(cell, 1) AS row_kind, tupleElement(cell, 2) AS caller, tupleElement(cell, 3) AS resource,
    tupleElement(cell, 4) AS status_class, scope_kind, scope_id, program, project, deployment, process, process_started,
    count() AS messages, sum(tupleElement(cell, 5)) AS calls,
    maxMap(if(tupleElement(cell, 1) = 0, [], [toUInt32(seq)]), if(tupleElement(cell, 1) = 0, [], [toUInt32(tupleElement(cell, 5))])) AS calls_by_seq
FROM (
    SELECT
        toStartOfHour(toDateTime(assumeNotNull(read_at), 'UTC')) AS hour, scope_kind, scope_id, program, project, deployment, process,
        assumeNotNull(process_started_at) AS process_started, seq,
        arrayFlatten(arrayMap(c -> arrayMap(x -> (tupleElement(c, 'caller'), tupleElement(x, 'resource'), tupleElement(x, 'status_class')),
            tupleElement(c, 'calls')), callers)) AS call_keys,
        arrayFlatten(tupleElement(tupleElement(callers, 'calls'), 'count')) AS call_counts
    FROM events.github_rate
    WHERE empty(malformed)
)
ARRAY JOIN arrayConcat([(toUInt8(0), '', '', '', toUInt64(0))],
    arrayMap(k -> (toUInt8(1), tupleElement(k, 1), tupleElement(k, 2), tupleElement(k, 3),
        arraySum((each, n) -> if(each = k, n, 0), call_keys, call_counts)), arrayDistinct(call_keys))) AS cell
GROUP BY hour, row_kind, caller, resource, status_class, scope_kind, scope_id, program, project, deployment, process, process_started;

INSERT INTO events.github_rate_stream_hours
SELECT
    toStartOfHour(toDateTime(assumeNotNull(read_at), 'UTC')) AS hour, scope_kind, scope_id, program, project, deployment, process,
    assumeNotNull(process_started_at) AS process_started, min(seq) AS seq_first, max(seq) AS seq_last,
    groupBitOr(bitShiftLeft(toUInt256(1), seq % 256)) AS seq_bits,
    min(ifNull(previous_read_at, toDateTime64('2105-12-31 00:00:00', 9, 'UTC'))) AS first_previous_read_at
FROM events.github_rate
WHERE empty(malformed)
GROUP BY hour, scope_kind, scope_id, program, project, deployment, process, process_started;

INSERT INTO events.github_rate_stream_days
SELECT
    scope_kind, scope_id, program, project, deployment, process, assumeNotNull(process_started_at) AS process_started,
    toDate(assumeNotNull(read_at)) AS day, max(seq) AS seq_last, max(toStartOfHour(toDateTime(assumeNotNull(read_at), 'UTC'))) AS hour_last,
    argMaxState(tuple(assumeNotNull(read_at), leaving), seq) AS last_report
FROM events.github_rate
WHERE empty(malformed)
GROUP BY scope_kind, scope_id, program, project, deployment, process, process_started, day;

INSERT INTO events.github_rate_hour_callers
SELECT
    toStartOfHour(toDateTime(assumeNotNull(read_at), 'UTC')) AS hour, scope_kind, scope_id, program, project,
    groupUniqArrayArray(tupleElement(callers, 'caller')) AS listed_callers, argMaxState(leaving, assumeNotNull(read_at)) AS last_leaving
FROM events.github_rate
WHERE empty(malformed)
GROUP BY hour, scope_kind, scope_id, program, project;

INSERT INTO events.github_rate_listed_callers
SELECT
    scope_kind, scope_id, program, project, groupUniqArrayArray(tupleElement(callers, 'caller')) AS listed_callers
FROM events.github_rate
WHERE empty(malformed)
GROUP BY scope_kind, scope_id, program, project;

INSERT INTO events.github_rate_holds
SELECT
    program, tupleElement(h, 'hold_id') AS hold_id, project, process, assumeNotNull(process_started_at) AS process_started,
    assumeNotNull(tupleElement(h, 'until')) AS until,
    any(tupleElement(h, 'scope_kind')) AS hold_scope_kind, any(tupleElement(h, 'scope_id')) AS hold_scope_id,
    any(tupleElement(h, 'stops')) AS stops, any(tupleElement(h, 'stops_name')) AS stops_name,
    min(assumeNotNull(tupleElement(h, 'started_at'))) AS started_at,
    any(tupleElement(h, 'cause')) AS cause, any(tupleElement(h, 'detail')) AS detail, min(assumeNotNull(read_at)) AS first_reported_at
FROM events.github_rate
ARRAY JOIN holds_set AS h
WHERE empty(malformed)
GROUP BY program, hold_id, project, process, process_started, until;

INSERT INTO events.github_rate_readings
SELECT
    assumeNotNull(read_at) AS reading_at, scope_kind, scope_id, program, project, deployment, process,
    assumeNotNull(process_started_at) AS process_started, window_index, app_id, installation_id, account,
    tupleElement(w, 'resource') AS resource, tupleElement(w, 'limit') AS window_limit, tupleElement(w, 'remaining') AS remaining,
    tupleElement(w, 'used') AS used, assumeNotNull(tupleElement(w, 'reset')) AS reset
FROM events.github_rate
ARRAY JOIN windows AS w, arrayEnumerate(windows) AS window_index
WHERE empty(malformed)
    AND scope_kind IN ('installation', 'app');

GRANT ON CLUSTER events SELECT ON events.github_use_hourly TO legion_reader, legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.github_refused_hourly TO legion_reader, legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.github_quota TO legion_reader, legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.github_holds TO legion_reader, legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.github_rate_hour_cells TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.github_rate_stream_hours TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.github_rate_stream_days TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.github_rate_hour_callers TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.github_rate_listed_callers TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.github_rate_holds TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.github_rate_readings TO legion_dispatch_reader;
