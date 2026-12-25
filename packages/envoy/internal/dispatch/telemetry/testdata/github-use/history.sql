INSERT INTO events.github_rate
WITH toDateTime('@T0@', 'UTC') AS t0,
    (tick -> tick * @CADENCE@ - if(tick % intDiv(720, @CADENCE@) = 1, @CADENCE@ - 1, 0)) AS minute_at
SELECT
    concat('github-rate.', program, '.', deployment, '.', process, '.', toString(toUnixTimestamp64Nano(started)), '.', scope_kind, '.', scope_id, '.', toString(seq)) AS message_id,
    scope_kind, scope_id, toUInt64(5341305) AS app_id, if(scope_kind = 'installation', toUInt64(scope_id), 0) AS installation_id,
    if(scope_kind = 'installation', concat('acct', scope_id), '') AS account, deployment, project, program, process,
    started AS process_started_at, seq, read_at, if(seq = 1, NULL, read_at - toIntervalMinute(m - minute_at(greatest(tick, 1) - 1))) AS previous_read_at,
    toUInt8(leaves AND m = @LEAVE_MINUTE@) AS leaving,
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
    program AS source, '' AS payload, '' AS subject, project AS project_key, now64(3) AS written_at
FROM (
    SELECT s, tick, m,
        multiIf(s % 10 < 2, 'dispatch', s % 10 < 9, 'legion-daemon', 'broker') AS program,
        if(program = 'legion-daemon', if(s % 13 = 7, 'PRIV', 'PUBLIC'), '') AS project,
        multiIf(s % 5 = 0, 'none', s % 5 = 1, 'app', 'installation') AS scope_kind,
        multiIf(scope_kind = 'none', program, scope_kind = 'app', '5341305', toString(171974190 + s % 7)) AS scope_id,
        concat('dep', toString(s % 50)) AS deployment,
        concat('proc', toString(s), '/1') AS process,
        s % 11 = 3 AND m >= @RESTART_MINUTE@ AS restarted,
        toDateTime64(if(restarted, t0 + INTERVAL @RESTART_MINUTE@ MINUTE, t0 - INTERVAL 1 HOUR) + toIntervalSecond(s % 60), 9, 'UTC') AS started,
        toUInt64(if(restarted, tick - @RESTART_TICK@, tick) + 1) AS seq,
        toDateTime64(t0 + toIntervalSecond(m * 60 + s % 50), 9, 'UTC') + toIntervalMillisecond(123) AS read_at,
        s % 17 = 0 AS leaves
    FROM (SELECT number % @STREAMS@ AS s, intDiv(number, @STREAMS@) + @FIRST_TICK@ AS tick, minute_at(tick) AS m FROM numbers(@COUNT@))
    WHERE NOT (cityHash64(s, m) % 5000 = 0)
        AND NOT (s % 3 = 0 AND m >= 8000 AND m < 8003)
        AND NOT (s % 4 = 1 AND m >= 12000 + s AND m < 12090 + s)
        AND NOT (leaves AND m > @LEAVE_MINUTE@)
)
