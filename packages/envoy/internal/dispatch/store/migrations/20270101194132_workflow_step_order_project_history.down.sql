-- pgmigrate:non-transactional
drop index concurrently if exists public.workflow_step_order_project_history;
