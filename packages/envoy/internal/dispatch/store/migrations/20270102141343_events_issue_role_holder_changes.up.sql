-- pgmigrate:non-transactional
-- The activity reads find the changes of the role holders of some issues among their other events.
create index concurrently if not exists events_issue_role_holder_changes
    on events (issue_key, created_at)
    where type = 'issue.role_holders_changed';
