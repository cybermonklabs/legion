-- pgmigrate:non-transactional
-- An issue's ordinary and pending target work share one ordered publisher window.
-- This index serves the pending half without widening older publishers' ordinary owner index.
-- The single concurrent non-unique build rewrites and refuses no row, permits ordinary reads
-- and writes, and can wait for older snapshots. A failed build is retried by the runner.
create index concurrently if not exists events_outbox_task_reconciliation_owner
    on events (issue_key, id) include (next_attempt_at)
    where published_at is null and type = 'workflow.task.dependency_changed' and payload->>'pending' = 'true';
