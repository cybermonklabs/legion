SELECT deployment, project, state_id, run, seq, first_seq, last_seq, kind, issue_key, at
FROM events.legion_state_events FINAL
WHERE project = 'LG'
ORDER BY seq
