-- R37's GitHub API use (LINUX-2194): each program that calls GitHub (Dispatch, each Legion daemon
-- and the broker) publishes, every minute, one github_rate message for each scope it calls under
-- (an installation, an App's own key, or its none scope), on the CI lane, as INFRA-3663's intake
-- plan defines it (section W1-I: the subjects, I1; the payload and the message id, I3; the holds,
-- I4; completeness by seq, I6). events.github_rate keeps one row for each message, keyed by the
-- message id, with each field as published; R37's views read it. REFERENCE.md says what each
-- column holds.
--
-- A message the stream stores twice, a publish again past the CI stream's 2-minute duplicate
-- window, is one row: its id, the envelope's source_event_id, is the key, and the envelope's
-- event_id, which each publish mints anew, is not. A message lost from its sequence is no row, so
-- its seq is missing from its (program, deployment, process, process_started_at, scope_kind,
-- scope_id), and no row of zero calls stands in for it.
--
-- The contract is checked, not trusted. Each time field must be RFC 3339 in UTC with Z, as Go's
-- time.Time marshals after .UTC(): 0 to 9 fraction digits. A field in any other form, another
-- offset, a number, an empty string, a unix time as a string, is no time: the column holds null and
-- the row names the field in malformed, so a change of encoding shows as malformed rows and never
-- as a time read some other way. previous_read_at is null on seq 1 and set on every later seq;
-- leaving is always a JSON boolean; each value of a closed set is one of that set; the source is
-- the program; and the message id is the one I3 builds from the payload. R37's views read no
-- malformed row; events.github_rate_malformed counts them.
--
-- As the first migration's typed tables: a ReplicatedReplacingMergeTree with fsync_after_insert,
-- fsync_part_directory and replicated_deduplication_window = 0, and a view that runs as its definer.

CREATE TABLE IF NOT EXISTS events.github_rate (
    message_id String,
    scope_kind LowCardinality(String),
    scope_id String,
    app_id UInt64,
    installation_id UInt64,
    account String,
    deployment String,
    project LowCardinality(String),
    program LowCardinality(String),
    process String,
    process_started_at Nullable(DateTime64(9, 'UTC')),
    seq UInt64,
    read_at Nullable(DateTime64(9, 'UTC')),
    previous_read_at Nullable(DateTime64(9, 'UTC')),
    leaving UInt8,
    windows Array(Tuple(resource String, limit UInt64, remaining UInt64, used UInt64, reset Nullable(DateTime64(9, 'UTC')))),
    callers Array(Tuple(caller String, calls Array(Tuple(resource String, status_class String, count UInt64)))),
    holds_set Array(Tuple(hold_id String, scope_kind String, scope_id String, stops String, stops_name String, started_at Nullable(DateTime64(9, 'UTC')), until Nullable(DateTime64(9, 'UTC')), cause String, detail String)),
    malformed Array(String),
    source String,
    payload String,
    subject String,
    project_key String,
    written_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY message_id
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.github_rate_mv TO events.github_rate
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    JSONExtractString(body, 'payload') AS message,
    '^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}([.][0-9]{1,9})?Z$' AS rfc3339_utc
SELECT
    JSONExtractString(body, 'source_event_id') AS message_id,
    JSONExtractString(message, 'scope_kind') AS scope_kind,
    JSONExtractString(message, 'scope_id') AS scope_id,
    JSONExtractUInt(message, 'app_id') AS app_id,
    JSONExtractUInt(message, 'installation_id') AS installation_id,
    JSONExtractString(message, 'account') AS account,
    JSONExtractString(message, 'deployment') AS deployment,
    JSONExtractString(message, 'project') AS project,
    JSONExtractString(message, 'program') AS program,
    JSONExtractString(message, 'process') AS process,
    if(JSONType(message, 'process_started_at') = 'String' AND match(JSONExtractString(message, 'process_started_at'), rfc3339_utc),
        parseDateTime64BestEffortOrNull(JSONExtractString(message, 'process_started_at'), 9, 'UTC'), NULL) AS process_started_at,
    JSONExtractUInt(message, 'seq') AS seq,
    if(JSONType(message, 'read_at') = 'String' AND match(JSONExtractString(message, 'read_at'), rfc3339_utc),
        parseDateTime64BestEffortOrNull(JSONExtractString(message, 'read_at'), 9, 'UTC'), NULL) AS read_at,
    if(JSONType(message, 'previous_read_at') = 'String' AND match(JSONExtractString(message, 'previous_read_at'), rfc3339_utc),
        parseDateTime64BestEffortOrNull(JSONExtractString(message, 'previous_read_at'), 9, 'UTC'), NULL) AS previous_read_at,
    toUInt8(JSONExtractBool(message, 'leaving')) AS leaving,
    CAST(arrayMap(w -> tuple(
            JSONExtractString(w, 'resource'),
            JSONExtractUInt(w, 'limit'),
            JSONExtractUInt(w, 'remaining'),
            JSONExtractUInt(w, 'used'),
            if(JSONType(w, 'reset') = 'String' AND match(JSONExtractString(w, 'reset'), rfc3339_utc),
                parseDateTime64BestEffortOrNull(JSONExtractString(w, 'reset'), 9, 'UTC'), NULL)),
        JSONExtractArrayRaw(message, 'windows')),
        'Array(Tuple(resource String, limit UInt64, remaining UInt64, used UInt64, reset Nullable(DateTime64(9, \'UTC\'))))') AS windows,
    CAST(arrayMap(c -> tuple(
            JSONExtractString(c, 'caller'),
            arrayMap(x -> tuple(JSONExtractString(x, 'resource'), JSONExtractString(x, 'status_class'), JSONExtractUInt(x, 'count')),
                JSONExtractArrayRaw(c, 'calls'))),
        JSONExtractArrayRaw(message, 'callers')),
        'Array(Tuple(caller String, calls Array(Tuple(resource String, status_class String, count UInt64))))') AS callers,
    CAST(arrayMap(h -> tuple(
            JSONExtractString(h, 'hold_id'),
            JSONExtractString(h, 'scope_kind'),
            JSONExtractString(h, 'scope_id'),
            JSONExtractString(h, 'stops'),
            JSONExtractString(h, 'stops_name'),
            if(JSONType(h, 'started_at') = 'String' AND match(JSONExtractString(h, 'started_at'), rfc3339_utc),
                parseDateTime64BestEffortOrNull(JSONExtractString(h, 'started_at'), 9, 'UTC'), NULL),
            if(JSONType(h, 'until') = 'String' AND match(JSONExtractString(h, 'until'), rfc3339_utc),
                parseDateTime64BestEffortOrNull(JSONExtractString(h, 'until'), 9, 'UTC'), NULL),
            JSONExtractString(h, 'cause'),
            JSONExtractString(h, 'detail')),
        JSONExtractArrayRaw(message, 'holds_set')),
        'Array(Tuple(hold_id String, scope_kind String, scope_id String, stops String, stops_name String, started_at Nullable(DateTime64(9, \'UTC\')), until Nullable(DateTime64(9, \'UTC\')), cause String, detail String))') AS holds_set,
    arrayFilter(field -> field != '', [
        if(scope_kind IN ('installation', 'app', 'none'), '', 'scope_kind'),
        if(program IN ('dispatch', 'legion-daemon', 'broker'), '', 'program'),
        if(JSONExtractString(body, 'source') = program, '', 'source'),
        if(JSONType(message, 'seq') IN ('Int64', 'UInt64') AND seq > 0, '', 'seq'),
        if(JSONHas(message, 'app_id') AND JSONType(message, 'app_id') IN ('Int64', 'UInt64', 'Null'), '', 'app_id'),
        if(JSONHas(message, 'installation_id') AND JSONType(message, 'installation_id') IN ('Int64', 'UInt64', 'Null'), '', 'installation_id'),
        if(process_started_at IS NULL, 'process_started_at', ''),
        if(process_started_at IS NULL
            OR message_id = concat('github-rate.', program, '.', deployment, '.', process, '.', toString(toUnixTimestamp64Nano(assumeNotNull(process_started_at))), '.', scope_kind, '.', scope_id, '.', toString(seq)),
            '', 'message_id'),
        if(read_at IS NULL, 'read_at', ''),
        if(JSONHas(message, 'previous_read_at') AND if(seq = 1, JSONType(message, 'previous_read_at') = 'Null', previous_read_at IS NOT NULL), '', 'previous_read_at'),
        if(JSONType(message, 'leaving') = 'Bool', '', 'leaving'),
        if(arrayExists(w -> tupleElement(w, 'reset') IS NULL, windows), 'windows.reset', ''),
        if(arrayExists(w -> JSONType(w, 'limit') NOT IN ('Int64', 'UInt64'), JSONExtractArrayRaw(message, 'windows')), 'windows.limit', ''),
        if(arrayExists(w -> JSONType(w, 'remaining') NOT IN ('Int64', 'UInt64'), JSONExtractArrayRaw(message, 'windows')), 'windows.remaining', ''),
        if(arrayExists(w -> JSONType(w, 'used') NOT IN ('Int64', 'UInt64'), JSONExtractArrayRaw(message, 'windows')), 'windows.used', ''),
        if(arrayExists(c -> arrayExists(x -> JSONType(x, 'count') NOT IN ('Int64', 'UInt64'), JSONExtractArrayRaw(c, 'calls')), JSONExtractArrayRaw(message, 'callers')),
            'callers.calls.count', ''),
        if(arrayExists(c -> arrayExists(x -> tupleElement(x, 'status_class') NOT IN ('2xx', '304', '3xx', '4xx', '5xx', 'error', 'refused'), tupleElement(c, 'calls')), callers),
            'callers.calls.status_class', ''),
        if(arrayExists(h -> tupleElement(h, 'scope_kind') NOT IN ('installation', 'app', 'user'), holds_set), 'holds_set.scope_kind', ''),
        if(arrayExists(h -> tupleElement(h, 'stops') NOT IN ('all', 'resource', 'caller'), holds_set), 'holds_set.stops', ''),
        if(arrayExists(h -> tupleElement(h, 'started_at') IS NULL, holds_set), 'holds_set.started_at', ''),
        if(arrayExists(h -> tupleElement(h, 'until') IS NULL, holds_set), 'holds_set.until', ''),
        if(arrayExists(h -> tupleElement(h, 'cause') NOT IN ('primary_limit', 'secondary_limit', 'budget_floor', 'own_backoff'), holds_set), 'holds_set.cause', ''),
        if(arrayExists(h -> JSONType(h, 'detail') != 'String', JSONExtractArrayRaw(message, 'holds_set')), 'holds_set.detail', '')
    ]) AS malformed,
    JSONExtractString(body, 'source') AS source,
    message AS payload,
    subject,
    project AS project_key,
    written_at
FROM events.bus
WHERE stream = 'ENVOY_CI_EVENTS'
    AND startsWith(subject, 'notifications.ci.')
    AND endsWith(subject, '.github_rate');

-- The malformed messages, counted: for each hour a message was first written in, its program and
-- deployment, and each field the message breaks the contract on, how many messages. It names no
-- project and no subject, so legion_reader reads it.
CREATE VIEW IF NOT EXISTS events.github_rate_malformed
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT
    toDateTime(toStartOfHour(first_written_at), 'UTC') AS hour,
    program,
    deployment,
    field,
    count() AS messages
FROM (
    SELECT message_id, any(program) AS program, any(deployment) AS deployment, any(malformed) AS fields, min(written_at) AS first_written_at
    FROM events.github_rate
    WHERE notEmpty(malformed)
    GROUP BY message_id
)
ARRAY JOIN fields AS field
GROUP BY hour, program, deployment, field;

GRANT ON CLUSTER events SELECT ON events.github_rate TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.github_rate_malformed TO legion_reader, legion_dispatch_reader;
