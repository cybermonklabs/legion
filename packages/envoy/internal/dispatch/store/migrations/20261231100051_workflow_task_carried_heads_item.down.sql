-- pgmigrate:non-transactional
drop index concurrently if exists public.workflow_task_carried_heads_item;
