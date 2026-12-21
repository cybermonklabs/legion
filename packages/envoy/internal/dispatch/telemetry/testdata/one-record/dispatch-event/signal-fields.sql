SELECT event_id, type, JSONExtractString(payload, 'observed'), JSONExtractString(JSONExtractString(payload, 'body'), 'head'),
       JSONExtractInt(payload, 'blocks', 'requirement')
FROM events.dispatch_events FINAL
WHERE project = 'TS'
ORDER BY event_id
