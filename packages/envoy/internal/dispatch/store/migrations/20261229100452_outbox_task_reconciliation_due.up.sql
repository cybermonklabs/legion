-- pgmigrate:non-transactional
-- Pending target work has its own due walk so older publishers can keep excluding it.
-- Only unpublished dependency reconciliations enter this index; completed associations stay
-- durable without making every publisher pass traverse their history.
-- This single concurrent non-unique build rewrites and refuses no row, permits ordinary reads
-- and writes, and can wait for older snapshots. A failed build is retried by the runner.
create index concurrently if not exists events_outbox_task_reconciliation_due
    on events (next_attempt_at nulls first, id) include (issue_key, created_at)
    where published_at is null and type = 'workflow.task.dependency_changed' and payload->>'pending' = 'true';
