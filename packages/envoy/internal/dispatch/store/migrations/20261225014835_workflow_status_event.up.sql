-- pgmigrate:non-transactional
-- Find the event that set an issue's standing status without walking unrelated edits.
create index concurrently if not exists events_workflow_status on events (issue_key, seq desc)
where type in ('issue.created', 'issue.closed', 'issue.reopened')
   or (type = 'issue.updated' and payload->'changed' @> '"status"'::jsonb);
