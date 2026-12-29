-- pgmigrate:non-transactional
-- Keep cancelled closes apart so a list need not fetch one event for each done issue.
create index concurrently if not exists events_cancelled_close
    on events (issue_key, seq)
    where type = 'issue.closed' and payload #>> '{close,disposition}' = 'cancelled';
