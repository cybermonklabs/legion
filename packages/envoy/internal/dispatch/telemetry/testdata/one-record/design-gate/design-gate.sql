-- Each design-gate change the daemon published is one row under its owner's id (deployment,
-- project, store, run and seq), however often the stream and the listener deliver it, with its
-- step and both answers as the daemon wrote them. copies counts the rows of one owner id.
SELECT deployment, project, state_id, run, seq, kind, issue_key,
    JSONExtractString(change, 'field') AS field, JSONExtractString(change, 'step') AS step,
    JSONExtract(change, 'old', 'Nullable(String)') AS old, JSONExtract(change, 'new', 'Nullable(String)') AS new,
    count() AS copies
FROM events.legion_state_events FINAL
ARRAY JOIN JSONExtractArrayRaw(event, 'changes') AS change
WHERE project = 'LEGION' AND issue_key = 'LEGION-1'
GROUP BY deployment, project, state_id, run, seq, kind, issue_key, field, step, old, new
ORDER BY seq
