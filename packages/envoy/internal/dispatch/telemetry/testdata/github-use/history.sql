CREATE DATABASE IF NOT EXISTS control ENGINE = Atomic;

CREATE VIEW events.github_use_fixture_clock AS
SELECT toDateTime('2026-11-09 12:00:00', 'UTC') AS starts,
    toDateTime64(starts + INTERVAL 45 DAY, 9, 'UTC') AS instant;

INSERT INTO events.project_visibility (project_key, visibility, event_id, is_snapshot, repositories, written_at)
SELECT project_key, visibility, 1, 1, [], toDateTime64((SELECT starts FROM events.github_use_fixture_clock), 3, 'UTC')
FROM values('project_key String, visibility String', ('PUBLIC', 'public'), ('PRIV', 'private'))
SETTINGS log_comment = 'github-use-seed-visibility';

SELECT throwIf(count() != 2
        OR countIf(project_key = 'PUBLIC' AND visibility = 'public') != 1
        OR countIf(project_key = 'PRIV' AND visibility = 'private') != 1,
    'GitHub history requires both project visibility snapshots before filling')
FROM events.project_visibility FINAL
WHERE project_key IN ('PUBLIC', 'PRIV') AND event_id = 1 AND is_snapshot = 1 AND empty(repositories);

CREATE VIEW control.github_use_history_rows AS
WITH assumeNotNull((SELECT starts FROM events.github_use_fixture_clock)) AS t0,
    1440 AS day_minutes, 8 AS streams,
    22 * day_minutes + 30 AS restart_minute, 20 * day_minutes AS leave_minute
SELECT
    concat('github-rate.', program, '.', deployment, '.', process, '.', toString(toUnixTimestamp64Nano(started)), '.', scope_kind, '.', scope_id, '.', toString(seq)) AS message_id,
    scope_kind, scope_id, toUInt64(5341305) AS app_id, if(scope_kind = 'installation', toUInt64(scope_id), 0) AS installation_id,
    if(scope_kind = 'installation', concat('acct', scope_id), '') AS account, deployment, project, program, process,
    started AS process_started_at, seq, read_at, if(seq = 1, NULL, read_at - INTERVAL 60 SECOND) AS previous_read_at,
    toUInt8(leaves AND m = leave_minute) AS leaving,
    if(scope_kind = 'none', [], [tuple('core', toUInt64(15000), toUInt64(15000 - m % 15000), toUInt64(m % 15000), read_at + INTERVAL 3600 SECOND)]) AS windows,
    arrayConcat(arrayMap(i -> tuple(concat('caller', toString(i)), multiIf(
            i = 0, arrayConcat([tuple('core', '2xx', toUInt64(m % 5 + 1))], if(m % 11 = 0, [tuple('core', 'refused', toUInt64(1))], [])),
            i = 1 AND m % 2 = 0, [tuple('core', '304', toUInt64(1))],
            i = 2 AND m % 3 = 0, [tuple('graphql', '2xx', toUInt64(3))],
            i = 3 AND m % 15 = 0, [tuple('core', '5xx', toUInt64(1))],
            i = 4 AND m % 7 = 0, [tuple('core', 'refused', toUInt64(2))],
            [])), range(12)),
        [tuple('', [tuple('core', '2xx', toUInt64(1))]),
            tuple('dup_caller', [tuple('core', '2xx', toUInt64(1))]),
            tuple('dup_caller', [tuple('core', '2xx', toUInt64(2))]),
            tuple('dup_pair', [tuple('core', '2xx', toUInt64(1)), tuple('core', '2xx', toUInt64(2))])]) AS callers,
    multiIf(
        scope_kind = 'installation' AND m % 720 IN (0, 1),
            [tuple(concat('installation:', scope_id, '@', toString(toUnixTimestamp64Milli(read_at - toIntervalSecond(m % 720 * 60 + 30)))), 'installation', scope_id, 'all', '',
                read_at - toIntervalSecond(m % 720 * 60 + 30), read_at + INTERVAL 60 SECOND, 'secondary_limit', concat('Retry-After: ', toString(90 + m % 720 * 60)))],
        cityHash64(s, m) % 997 = 0,
            [tuple(concat(if(scope_kind = 'none', 'user', scope_kind), ':', scope_id, '/p', toString(s), '@', toString(toUnixTimestamp(read_at) * 1000)),
                if(scope_kind = 'none', 'user', scope_kind), scope_id, 'caller', 'caller0', read_at - INTERVAL 20 SECOND, read_at + INTERVAL 40 SECOND, 'own_backoff', 'x')],
        []) AS holds_set,
    if(cityHash64(s, m) % 7001 = 1, ['leaving'], []) AS malformed,
    program AS source, '' AS payload, '' AS subject, project AS project_key, toDateTime64(read_at, 3, 'UTC') AS written_at
FROM (
    SELECT s, m,
        multiIf(s % 10 < 2, 'dispatch', s % 10 < 9, 'legion-daemon', 'broker') AS program,
        if(program = 'legion-daemon', if(s % 13 = 7, 'PRIV', 'PUBLIC'), '') AS project,
        multiIf(s % 5 = 0, 'none', s % 5 = 1, 'app', 'installation') AS scope_kind,
        multiIf(scope_kind = 'none', program, scope_kind = 'app', '5341305', toString(171974190 + s % 7)) AS scope_id,
        concat('dep', toString(s % 50)) AS deployment,
        concat('proc', toString(s), '/1') AS process,
        s % 11 = 3 AND m >= restart_minute AS restarted,
        toDateTime64(if(restarted, t0 + toIntervalMinute(restart_minute), t0 - INTERVAL 1 HOUR) + toIntervalSecond(s % 60), 9, 'UTC') AS started,
        toUInt64(if(restarted, m - restart_minute, m) + 1) AS seq,
        toDateTime64(t0 + toIntervalSecond(m * 60 + s % 50), 9, 'UTC') + toIntervalMillisecond(123) AS read_at,
        s % 17 = 0 AS leaves
    FROM (
        SELECT number % streams AS s, intDiv(number, streams) AS m
        FROM numbers({first_day:UInt64} * day_minutes * streams, {days:UInt64} * day_minutes * streams)
    )
    WHERE NOT (cityHash64(s, m) % 5000 = 0)
        AND NOT (s % 3 = 0 AND m >= 8000 AND m < 8003)
        AND NOT (s % 4 = 1 AND m >= 12000 + s AND m < 12090 + s)
        AND NOT (leaves AND m > leave_minute)
);

INSERT INTO events.github_rate
SELECT * FROM control.github_use_history_rows(first_day = 0, days = 45)
SETTINGS max_threads = 1, max_insert_threads = 1, max_block_size = 2048, max_insert_block_size = 2048, min_insert_block_size_rows = 2048,
    log_comment = 'github-use-seed-history';

INSERT INTO events.github_rate
SELECT * FROM control.github_use_history_rows(first_day = 40, days = 1)
WHERE cityHash64(message_id) % 2 = 0
SETTINGS log_comment = 'github-use-seed-replay';

DROP VIEW control.github_use_history_rows SYNC;
