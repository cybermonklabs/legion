-- pgmigrate:non-transactional
drop index concurrently if exists public.workflow_task_attempts_first_run_history;
