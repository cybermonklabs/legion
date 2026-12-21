-- pgmigrate:non-transactional
-- Check-in history walks the issue's check-ins, not its whole event log.
create index concurrently if not exists events_issue_plan_updates
    on events (issue_key, seq)
    where issue_key is not null and type = 'plan.updated';
