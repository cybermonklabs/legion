SELECT event_id, type, project, issue_key, actor_kind, actor_id, JSONExtractString(payload, 'status')
FROM events.dispatch_events FINAL
WHERE project = 'TT'
ORDER BY event_id
