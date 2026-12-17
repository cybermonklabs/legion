SELECT JSONExtractString(body, 'source_event_id') AS event_id, subject, count()
FROM events.bus
WHERE JSONExtractString(body, 'source') = 'dispatch' AND JSONExtractString(body, 'source_event_id') IN ('101', '102')
GROUP BY event_id, subject
ORDER BY event_id, subject
