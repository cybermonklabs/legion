CREATE DATABASE IF NOT EXISTS control ENGINE = Atomic;

INSERT INTO events.project_visibility (project_key, visibility, event_id, is_snapshot, repositories) VALUES
    ('PUBLIC', 'public', 1, 1, []),
    ('PRIV', 'private', 1, 1, []);

SELECT throwIf(count() != 2
        OR countIf(project_key = 'PUBLIC' AND visibility = 'public') != 1
        OR countIf(project_key = 'PRIV' AND visibility = 'private') != 1,
    'GitHub history requires both project visibility snapshots before filling')
FROM events.project_visibility FINAL
WHERE project_key IN ('PUBLIC', 'PRIV') AND event_id = 1 AND is_snapshot = 1 AND empty(repositories);

CREATE VIEW control.github_use_fixture_clock AS
SELECT toDateTime('2026-11-10 12:00:00', 'UTC') AS starts,
    toDateTime64(starts + INTERVAL 45 DAY, 9, 'UTC') AS instant;

CREATE VIEW control.github_use_history_rows AS
WITH assumeNotNull((SELECT starts FROM control.github_use_fixture_clock)) AS t0,
    4 AS cadence, 720 AS hold_minutes, 1440 AS day_minutes, 8 AS streams,
    7996 AS short_start, 8008 AS short_end, 11996 AS long_start, 12100 AS long_end,
    (m -> (m >= short_start AND m < short_end) OR (m >= long_start AND m < long_end)) AS dense,
    ((m, first, last) -> least(greatest(m, first), last) - first) AS span_minutes,
    ((m, first, last) -> span_minutes(m, first, last) - intDiv(span_minutes(m, first, last), cadence)) AS extra_samples,
    (m -> intDiv(m, cadence) + extra_samples(m, short_start, short_end) + extra_samples(m, long_start, long_end)) AS tick_at,
    22 * day_minutes + 8 * cadence AS restart_sample,
    tick_at(restart_sample) AS restart_tick, tick_at(20 * day_minutes) AS leave_tick,
    (m -> m - if(NOT dense(m) AND m % hold_minutes = cadence, cadence - 1, 0)) AS minute_at
SELECT
    concat('github-rate.', program, '.', deployment, '.', process, '.', toString(toUnixTimestamp64Nano(started)), '.', scope_kind, '.', scope_id, '.', toString(seq)) AS message_id,
    scope_kind, scope_id, toUInt64(5341305) AS app_id, if(scope_kind = 'installation', toUInt64(scope_id), 0) AS installation_id,
    if(scope_kind = 'installation', concat('acct', scope_id), '') AS account, deployment, project, program, process,
    started AS process_started_at, seq, read_at, if(seq = 1, NULL, read_at - toIntervalMinute(m - previous_m)) AS previous_read_at,
    toUInt8(leaves AND tick = leave_tick) AS leaving,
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
        scope_kind = 'installation' AND m % hold_minutes IN (0, 1),
            [tuple(concat('installation:', scope_id, '@', toString(toUnixTimestamp64Milli(read_at - toIntervalSecond(m % hold_minutes * 60 + 30)))), 'installation', scope_id, 'all', '',
                read_at - toIntervalSecond(m % hold_minutes * 60 + 30), read_at + INTERVAL 60 SECOND, 'secondary_limit', concat('Retry-After: ', toString(90 + m % hold_minutes * 60)))],
        cityHash64(s, m) % 997 = 0,
            [tuple(concat(if(scope_kind = 'none', 'user', scope_kind), ':', scope_id, '/p', toString(s), '@', toString(toUnixTimestamp(read_at) * 1000)),
                if(scope_kind = 'none', 'user', scope_kind), scope_id, 'caller', 'caller0', read_at - INTERVAL 20 SECOND, read_at + INTERVAL 40 SECOND, 'own_backoff', 'x')],
        []) AS holds_set,
    if(NOT gap_witness AND cityHash64(s, m) % 7001 = 1, ['leaving'], []) AS malformed,
    program AS source, '' AS payload, '' AS subject, project AS project_key, now64(3) AS written_at
FROM (
    SELECT s, tick_at(sample) AS tick, minute_at(sample) AS m,
        minute_at(greatest(sample, cadence) - if(dense(greatest(sample, 1) - 1), 1, cadence)) AS previous_m,
        ((s = 3 AND m BETWEEN 7992 AND 8012) OR (s = 1 AND m BETWEEN 12000 AND 12091)) AS gap_witness,
        multiIf(s % 10 < 2, 'dispatch', s % 10 < 9, 'legion-daemon', 'broker') AS program,
        if(program = 'legion-daemon', if(s % 13 = 7, 'PRIV', 'PUBLIC'), '') AS project,
        multiIf(s % 5 = 0, 'none', s % 5 = 1, 'app', 'installation') AS scope_kind,
        multiIf(scope_kind = 'none', program, scope_kind = 'app', '5341305', toString(171974190 + s % 7)) AS scope_id,
        concat('dep', toString(s % 50)) AS deployment,
        concat('proc', toString(s), '/1') AS process,
        s % 11 = 3 AND tick >= restart_tick AS restarted,
        toDateTime64(if(restarted, t0 + toIntervalMinute(minute_at(restart_sample)), t0 - INTERVAL 1 HOUR) + toIntervalSecond(s % 60), 9, 'UTC') AS started,
        toUInt64(if(restarted, tick - restart_tick, tick) + 1) AS seq,
        toDateTime64(t0 + toIntervalSecond(m * 60 + s % 50), 9, 'UTC') + toIntervalMillisecond(123) AS read_at,
        s % 17 = 0 AS leaves
    FROM (
        SELECT number % streams AS s, intDiv(number, streams) AS sample
        FROM numbers({first_day:UInt64} * day_minutes * streams, {days:UInt64} * day_minutes * streams)
        WHERE sample % cadence = 0 OR dense(sample)
    )
    WHERE (gap_witness OR cityHash64(s, m) % 5000 != 0)
        AND NOT (s % 3 = 0 AND m >= 8000 AND m < 8003)
        AND NOT (s % 4 = 1 AND m >= 12000 + s AND m < 12090 + s AND NOT (s = 1 AND m = 12001))
        AND NOT (leaves AND tick > leave_tick)
        AND throwIf(cadence < 2 OR hold_minutes % cadence != 0 OR day_minutes % hold_minutes != 0
            OR short_start % cadence != 0 OR short_end % cadence != 0 OR long_start % cadence != 0 OR long_end % cadence != 0,
            'GitHub fixture samples must divide the hold period and day evenly and align with the dense windows') = 0
);

INSERT INTO events.github_rate
SELECT * FROM control.github_use_history_rows(first_day = 0, days = 45)
SETTINGS max_threads = 1, max_insert_threads = 1, max_block_size = 2048, max_insert_block_size = 2048, min_insert_block_size_rows = 2048;

INSERT INTO events.github_rate
SELECT * FROM control.github_use_history_rows(first_day = 40, days = 1)
WHERE cityHash64(message_id) % 2 = 0;

DROP VIEW control.github_use_history_rows SYNC;
