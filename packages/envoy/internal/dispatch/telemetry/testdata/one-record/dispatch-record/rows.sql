SELECT event_id, type, project, issue_key, actor_id, JSONExtractString(payload, 'role'), issued_at
FROM events.dispatch_records FINAL
WHERE project = 'TT'
