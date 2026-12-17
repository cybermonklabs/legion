SELECT event_id, type, project, issue_key, actor_kind, actor_id, JSONExtractString(payload, 'check'), JSONExtractString(payload, 'head'), JSONExtractString(payload, 'state'), JSONExtractString(payload, 'reason'), JSONExtractUInt(payload, 'serial')
FROM events.dispatch_events FINAL
WHERE project = 'CS'
ORDER BY event_id
