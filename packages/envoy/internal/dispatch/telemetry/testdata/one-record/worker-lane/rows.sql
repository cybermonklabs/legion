SELECT deployment, project, run, outbox_key, event_index, kind, issue_key, role, session, at,
       JSONExtractString(event, 'notice'), JSONExtractString(event, 'from'),
       JSONExtractString(event, 'to'), JSONExtractString(event, 'reason'),
       JSONExtractString(event, 'text_sha256'), JSONHas(event, 'text'), JSONExtractInt(event, 'state_seq')
FROM events.legion_worker_events FINAL
WHERE project = 'WK'
ORDER BY event_index
