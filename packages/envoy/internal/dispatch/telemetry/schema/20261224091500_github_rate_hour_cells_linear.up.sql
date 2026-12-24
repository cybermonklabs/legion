ALTER TABLE events.github_rate_hour_cells_mv MODIFY QUERY
SELECT
    hour,
    row_kind,
    caller,
    resource,
    status_class,
    scope_kind,
    scope_id,
    program,
    project,
    deployment,
    process,
    process_started,
    count() AS messages,
    sum(message_calls) AS calls,
    maxMap(if(row_kind = 0, [], [toUInt32(seq)]), if(row_kind = 0, [], [toUInt32(message_calls)])) AS calls_by_seq
FROM (
    SELECT
        message_row,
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
        seq,
        sum(tupleElement(cell, 5)) AS message_calls
    FROM (
        SELECT
            rowNumberInAllBlocks() AS message_row,
            toStartOfHour(toDateTime(assumeNotNull(read_at), 'UTC')) AS hour,
            scope_kind,
            scope_id,
            program,
            project,
            deployment,
            process,
            assumeNotNull(process_started_at) AS process_started,
            seq,
            arrayConcat([(toUInt8(0), '', '', '', toUInt64(0))],
                arrayFlatten(arrayMap(c -> arrayMap(x -> (toUInt8(1), tupleElement(c, 'caller'), tupleElement(x, 'resource'), tupleElement(x, 'status_class'), tupleElement(x, 'count')),
                    tupleElement(c, 'calls')), callers))) AS cells
        FROM events.github_rate
        WHERE empty(malformed)
    )
    ARRAY JOIN cells AS cell
    GROUP BY message_row, hour, row_kind, caller, resource, status_class, scope_kind, scope_id, program, project, deployment, process, process_started, seq
)
GROUP BY hour, row_kind, caller, resource, status_class, scope_kind, scope_id, program, project, deployment, process, process_started;
