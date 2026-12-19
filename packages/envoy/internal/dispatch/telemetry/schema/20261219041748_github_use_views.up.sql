-- R37's views (LINUX-2194): the one engine of R37's figures, which R37's panel reads alone. Each
-- reads events.github_rate (INFRA-3663's intake plan v15, section W1-I) as the store holds it, one
-- row for each message (FINAL), and leaves out a malformed message, which events.github_rate_malformed
-- counts, and a message of a project not marked public, as every view legion_reader reads does
-- (REFERENCE.md, the private rule). No view and no reader calls GitHub.
--
-- events.github_use_hourly gives, for each hour by read_at and each scope (an installation, an App's
-- own key, or a program's none scope), each program's and caller's calls by rate resource and status
-- class. It never reads a figure the messages do not give as zero:
--   - a caller reads zero only where the hour's messages list it with calls: [] and with no call;
--   - an hour of a program on a scope is "not collected", for each caller the program lists on that
--     scope, with no figure, where a seq of one (program, deployment, process, process_started_at,
--     scope_kind, scope_id) is missing in that hour (I6), or where the program sent no message of
--     that scope in the hour and was expected: it sent one in the 7 days before, and the last it sent
--     before the hour did not carry leaving.
-- A missing seq's hour is read from the message after it: its previous_read_at is the read_at of
-- the last message missing, so one missing message's hour is known, and two or more span the hours
-- from the message before them to that time.
-- events.github_quota gives each installation's and App's windows at each reading, and
-- events.github_holds each hold once, by its program and hold_id.

CREATE VIEW IF NOT EXISTS events.github_use_hourly
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    messages AS (
        SELECT program, deployment, process, process_started_at, scope_kind, scope_id, seq, leaving, callers,
            toDateTime(assumeNotNull(read_at), 'UTC') AS read_time,
            toDateTime(assumeNotNull(previous_read_at), 'UTC') AS previous_read_time,
            toDateTime(assumeNotNull(process_started_at), 'UTC') AS started_time,
            toStartOfHour(read_time) AS hour
        FROM events.github_rate FINAL
        WHERE empty(malformed)
            AND (project = '' OR project IN (SELECT project_key FROM events.public_projects))
    ),
    figures AS (
        SELECT hour, scope_kind, scope_id, program, caller, resource, status_class, calls,
            countIf(resource != '') OVER (PARTITION BY hour, scope_kind, scope_id, program, caller) AS with_calls
        FROM (
            SELECT hour, scope_kind, scope_id, program, tupleElement(c, 'caller') AS caller, tupleElement(x, 'resource') AS resource,
                tupleElement(x, 'status_class') AS status_class, sum(tupleElement(x, 'count')) AS calls
            FROM messages
            ARRAY JOIN callers AS c
            LEFT ARRAY JOIN tupleElement(c, 'calls') AS x
            GROUP BY hour, scope_kind, scope_id, program, caller, resource, status_class
        )
    ),
    listed AS (
        SELECT program, scope_kind, scope_id, groupUniqArrayArray(arrayMap(c -> tupleElement(c, 'caller'), callers)) AS listed_callers
        FROM messages
        GROUP BY program, scope_kind, scope_id
    ),
    gaps AS (
        SELECT DISTINCT program, scope_kind, scope_id,
            toDateTime(arrayJoin(range(toUInt32(toStartOfHour(if(seq = seq_before + 2, previous_read_time, after_time))),
                toUInt32(toStartOfHour(previous_read_time)) + 1, 3600)), 'UTC') AS gap_hour
        FROM (
            SELECT program, scope_kind, scope_id, seq, previous_read_time,
                lagInFrame(seq, 1, 0) OVER process_scope AS seq_before,
                lagInFrame(read_time, 1, started_time) OVER process_scope AS after_time
            FROM messages
            WINDOW process_scope AS (PARTITION BY program, deployment, process, process_started_at, scope_kind, scope_id ORDER BY seq
                ROWS BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW)
        )
        WHERE seq > seq_before + 1
    ),
    heard AS (
        SELECT program, scope_kind, scope_id,
            arraySort(x -> tupleElement(x, 1), groupArray((hour, left_after))) AS seen
        FROM (
            SELECT program, scope_kind, scope_id, hour, argMax(leaving, read_time) AS left_after
            FROM messages AS heard_from
            GROUP BY program, scope_kind, scope_id, hour
        )
        GROUP BY program, scope_kind, scope_id
    ),
    slots AS (
        SELECT program, scope_kind, scope_id, slot AS hour,
            has(arrayMap(x -> tupleElement(x, 1), seen), slot) AS has_figures,
            arrayLastIndex(x -> tupleElement(x, 1) < slot, seen) AS before,
            before > 0 AND tupleElement(seen[before], 1) >= slot - INTERVAL 7 DAY AND tupleElement(seen[before], 2) = 0 AS expected,
            (program, scope_kind, scope_id, slot) IN (SELECT program, scope_kind, scope_id, gap_hour FROM gaps) AS in_gap,
            multiIf(in_gap, 'not collected', has_figures, 'collected', expected, 'not collected', '') AS state
        FROM heard
        ARRAY JOIN arrayMap(s -> toDateTime(s, 'UTC'), range(toUInt32(tupleElement(seen[1], 1)),
            toUInt32(least(toStartOfHour(now('UTC')), tupleElement(seen[-1], 1) + INTERVAL 7 DAY)) + 1, 3600)) AS slot
    )
SELECT slots.hour AS hour, scope_kind, scope_id, program, caller, resource, status_class, CAST(calls AS Nullable(UInt64)) AS calls, state
FROM slots
INNER JOIN figures USING (hour, scope_kind, scope_id, program)
WHERE state = 'collected' AND (resource != '' OR with_calls = 0)
UNION ALL
SELECT hour, scope_kind, scope_id, program, caller, '' AS resource, '' AS status_class, CAST(NULL AS Nullable(UInt64)) AS calls, state
FROM slots
INNER JOIN listed USING (program, scope_kind, scope_id)
ARRAY JOIN listed_callers AS caller
WHERE state = 'not collected';

CREATE VIEW IF NOT EXISTS events.github_quota
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT
    assumeNotNull(read_at) AS read_at,
    scope_kind,
    scope_id,
    app_id,
    installation_id,
    account,
    program,
    deployment,
    process,
    tupleElement(w, 'resource') AS resource,
    tupleElement(w, 'limit') AS `limit`,
    tupleElement(w, 'remaining') AS remaining,
    tupleElement(w, 'used') AS used,
    assumeNotNull(tupleElement(w, 'reset')) AS reset
FROM events.github_rate FINAL
ARRAY JOIN windows AS w
WHERE empty(malformed)
    AND scope_kind IN ('installation', 'app')
    AND (project = '' OR project IN (SELECT project_key FROM events.public_projects));

CREATE VIEW IF NOT EXISTS events.github_holds
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT
    program,
    hold_key AS hold_id,
    any(hold_scope_kind) AS scope_kind,
    any(hold_scope_id) AS scope_id,
    any(hold_stops) AS stops,
    any(hold_stops_name) AS stops_name,
    min(started) AS started_at,
    max(ended) AS until,
    any(hold_cause) AS cause,
    any(hold_detail) AS detail,
    min(reported_at) AS first_reported_at,
    uniqExact(process, process_started_at) AS processes
FROM (
    SELECT program, process, process_started_at, assumeNotNull(read_at) AS reported_at,
        tupleElement(h, 'hold_id') AS hold_key,
        tupleElement(h, 'scope_kind') AS hold_scope_kind,
        tupleElement(h, 'scope_id') AS hold_scope_id,
        tupleElement(h, 'stops') AS hold_stops,
        tupleElement(h, 'stops_name') AS hold_stops_name,
        assumeNotNull(tupleElement(h, 'started_at')) AS started,
        assumeNotNull(tupleElement(h, 'until')) AS ended,
        tupleElement(h, 'cause') AS hold_cause,
        tupleElement(h, 'detail') AS hold_detail
    FROM events.github_rate FINAL
    ARRAY JOIN holds_set AS h
    WHERE empty(malformed)
        AND (project = '' OR project IN (SELECT project_key FROM events.public_projects))
)
GROUP BY program, hold_key;

GRANT ON CLUSTER events SELECT ON events.github_use_hourly TO legion_reader, legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.github_quota TO legion_reader, legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.github_holds TO legion_reader, legion_dispatch_reader;
