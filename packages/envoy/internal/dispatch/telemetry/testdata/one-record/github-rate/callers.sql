SELECT message_id, tupleElement(c, 'caller') AS caller, length(tupleElement(c, 'calls')),
    arrayStringConcat(arrayMap(x -> concat(tupleElement(x, 'resource'), '/', tupleElement(x, 'status_class'), ' ', toString(tupleElement(x, 'count'))), tupleElement(c, 'calls')), ', ')
FROM events.github_rate FINAL
ARRAY JOIN callers AS c
ORDER BY message_id, caller
