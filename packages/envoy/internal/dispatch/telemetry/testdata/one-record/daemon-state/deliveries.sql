SELECT JSONExtractUInt(JSONExtractString(body, 'payload'), 'firstSeq') AS first_seq, count(), uniqExact(JSONExtractString(body, 'event_id'))
FROM events.bus
WHERE subject = 'notifications.legion.lg.state'
GROUP BY first_seq
ORDER BY first_seq
