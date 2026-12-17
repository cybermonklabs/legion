SELECT deployment, project, seq, kind, issue_key
FROM events.legion_state_events FINAL
WHERE project = 'RD'
ORDER BY seq
