-- Three streams of TestGithubUseViewsReadThirtyDaysUnderTheReaderLimits's fixture, at the edges of
-- what events.github_use_hourly reads. A daemon's stream on installation 171974193 sends seq 1 to
-- 10 on day 1, listing old_caller, which no message lists again; it is quiet until day 40, where
-- seq 11 is lost and 12 to 20 arrive, so its one missing hour lies 39 days after the message
-- before it, past the 7 days the view reads before its window. A broker's stream on installation
-- 171974196, the only stream of its program on that scope, sends seq 1 to 10 on day 1 and is quiet
-- until day 40, where seq 11 and 12 are lost and 13 to 20 arrive: the hours from day 1 to day 40
-- are the gap's, and those in the window read "not collected" though the broker sent no message
-- there before day 40.
INSERT INTO events.github_rate
WITH (SELECT starts FROM events.github_use_fixture_clock) AS t0, toDateTime64(t0 - INTERVAL 1 HOUR, 9, 'UTC') AS started
SELECT
    concat('github-rate.legion-daemon.edge.edge-quiet/1.', toString(toUnixTimestamp64Nano(started)), '.installation.171974193.', toString(seq)) AS message_id,
    'installation' AS scope_kind, '171974193' AS scope_id, toUInt64(5341305) AS app_id, toUInt64(171974193) AS installation_id,
    'acct171974193' AS account, 'edge' AS deployment, 'PUBLIC' AS project, 'legion-daemon' AS program, 'edge-quiet/1' AS process,
    started AS process_started_at, seq,
    toDateTime64(if(seq <= 10, t0 + INTERVAL 1 DAY + toIntervalMinute(seq - 1), t0 + INTERVAL 40 DAY + toIntervalMinute(seq - 11)) + INTERVAL 7 SECOND, 9, 'UTC') AS read_at,
    if(seq = 1, NULL, read_at - INTERVAL 60 SECOND) AS previous_read_at,
    toUInt8(0) AS leaving,
    [tuple('core', toUInt64(15000), toUInt64(14000), toUInt64(1000), read_at + INTERVAL 3600 SECOND)] AS windows,
    arrayConcat([tuple('caller0', [tuple('core', '2xx', toUInt64(1))])], if(seq <= 10, [tuple('old_caller', [tuple('core', '2xx', toUInt64(1))])], [])) AS callers,
    [] AS holds_set, [] AS malformed, 'legion-daemon' AS source, '' AS payload, '' AS subject, 'PUBLIC' AS project_key, toDateTime64(read_at, 3, 'UTC') AS written_at
FROM (SELECT toUInt64(number + 1) AS seq FROM numbers(20) WHERE number + 1 != 11)
SETTINGS log_comment = 'github-use-seed-edge-quiet';

INSERT INTO events.github_rate
WITH (SELECT starts FROM events.github_use_fixture_clock) AS t0, toDateTime64(t0 - INTERVAL 1 HOUR, 9, 'UTC') AS started
SELECT
    concat('github-rate.broker.edge.edge-lost/1.', toString(toUnixTimestamp64Nano(started)), '.installation.171974196.', toString(seq)) AS message_id,
    'installation' AS scope_kind, '171974196' AS scope_id, toUInt64(5341305) AS app_id, toUInt64(171974196) AS installation_id,
    'acct171974196' AS account, 'edge' AS deployment, '' AS project, 'broker' AS program, 'edge-lost/1' AS process,
    started AS process_started_at, seq,
    toDateTime64(if(seq <= 10, t0 + INTERVAL 1 DAY + toIntervalMinute(seq - 1), t0 + INTERVAL 40 DAY + toIntervalMinute(seq - 11)) + INTERVAL 9 SECOND, 9, 'UTC') AS read_at,
    if(seq = 1, NULL, read_at - INTERVAL 60 SECOND) AS previous_read_at,
    toUInt8(0) AS leaving,
    [tuple('core', toUInt64(15000), toUInt64(14000), toUInt64(1000), read_at + INTERVAL 3600 SECOND)] AS windows,
    [tuple('airlock:default', [tuple('core', '2xx', toUInt64(2))])] AS callers,
    [] AS holds_set, [] AS malformed, 'broker' AS source, '' AS payload, '' AS subject, '' AS project_key, toDateTime64(read_at, 3, 'UTC') AS written_at
FROM (SELECT toUInt64(number + 1) AS seq FROM numbers(20) WHERE number + 1 NOT IN (11, 12))
SETTINGS log_comment = 'github-use-seed-edge-lost';

INSERT INTO events.github_rate
WITH (SELECT starts FROM events.github_use_fixture_clock) AS t0, toDateTime64(t0, 9, 'UTC') AS started,
    (SELECT instant + INTERVAL 1 HOUR FROM events.github_use_fixture_clock) AS read_at
SELECT
    concat('github-rate.broker.edge.edge-future/1.', toString(toUnixTimestamp64Nano(started)), '.installation.171974195.1') AS message_id,
    'installation' AS scope_kind, '171974195' AS scope_id, toUInt64(5341305) AS app_id, toUInt64(171974195) AS installation_id,
    'acct171974195' AS account, 'edge' AS deployment, '' AS project, 'broker' AS program, 'edge-future/1' AS process,
    started AS process_started_at, toUInt64(1) AS seq, read_at, CAST(NULL AS Nullable(DateTime64(9, 'UTC'))) AS previous_read_at,
    toUInt8(0) AS leaving,
    [tuple('core', toUInt64(15000), toUInt64(14999), toUInt64(1), read_at + INTERVAL 3600 SECOND)] AS windows,
    [tuple('caller0', [tuple('core', '2xx', toUInt64(1))])] AS callers,
    [] AS holds_set, [] AS malformed, 'broker' AS source, '' AS payload, '' AS subject, '' AS project_key, toDateTime64(read_at, 3, 'UTC') AS written_at
SETTINGS log_comment = 'github-use-seed-edge-future';

SYSTEM FLUSH LOGS query_log;

CREATE TABLE events.github_use_seed_probe
(
    log_comment String,
    written_rows UInt64,
    written_bytes UInt64,
    query_duration_ms UInt64
)
ENGINE = MergeTree ORDER BY log_comment;

INSERT INTO events.github_use_seed_probe
SELECT log_comment, written_rows, written_bytes, query_duration_ms
FROM system.query_log
WHERE type = 'QueryFinish' AND is_initial_query AND startsWith(log_comment, 'github-use-seed-');
