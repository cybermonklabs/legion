-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own, and the missing-run check's read of the newest CI delivery then scans ci_workflow_runs.
drop index concurrently if exists ci_workflow_runs_last_delivery;
