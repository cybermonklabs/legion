-- pgmigrate:non-transactional
drop index concurrently if exists public.workflow_task_slots_first_run_history;
