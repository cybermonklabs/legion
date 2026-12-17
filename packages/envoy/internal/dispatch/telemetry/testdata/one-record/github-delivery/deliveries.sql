SELECT subject, count(), uniqExact(JSONExtractString(body, 'event_id'))
FROM events.bus
WHERE JSONExtractString(body, 'source_event_id') = '6f1e2d3c-4b5a-11f1-9e8d-7c6b5a4f3e2d'
GROUP BY subject
ORDER BY subject
