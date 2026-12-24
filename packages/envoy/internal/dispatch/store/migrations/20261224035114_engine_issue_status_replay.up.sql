-- pgmigrate:non-transactional
-- The snapshot reads each done issue's retained close without paging the project journal.
--
-- drop index concurrently if exists events_engine_issue_status_replay;
-- delete from schema_migrations where version = 20261224035114;

create index concurrently if not exists events_engine_issue_status_replay
    on events (engine_project, engine_issue_key, event_seq desc)
    where event_seq is not null and type = 'issue.status_changed';
