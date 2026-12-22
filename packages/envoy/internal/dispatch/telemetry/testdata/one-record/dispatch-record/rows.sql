SELECT event_id, type, project, issue_key, actor_id, JSONExtractString(payload, 'id'), JSONExtractString(payload, 'role'), JSONExtractRaw(payload, 'step'), JSONExtractString(payload, 'result'), issued_at
FROM events.dispatch_records FINAL
WHERE project = 'TT'
ORDER BY event_id
