-- Run outside a transaction after rolling back the native issue-list reader.
drop index concurrently if exists public.workflow_task_attempts_visibility_step_prefix;
