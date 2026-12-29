-- The old issue-list reader can use the primary key again after rollback.
drop index concurrently if exists public.workflow_task_attempts_step_prefix;
