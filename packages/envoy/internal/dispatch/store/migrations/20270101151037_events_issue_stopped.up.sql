-- pgmigrate:non-transactional
-- Workflow reads find the stop notices of one issue among its other events.
create index concurrently if not exists events_issue_stopped
    on events (issue_key, seq desc)
    where type = 'issue.stopped';
