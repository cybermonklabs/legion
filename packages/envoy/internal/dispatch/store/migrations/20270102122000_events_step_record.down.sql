-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. The read of a run's newest step.recorded then scans the log.
drop index concurrently if exists public.events_step_record;
