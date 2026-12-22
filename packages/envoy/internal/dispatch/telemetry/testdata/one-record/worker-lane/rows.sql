SELECT deployment, project, run, outbox_key, event_index, kind, issue_key, role, session, at
FROM events.legion_worker_events FINAL
WHERE project = 'WK'
