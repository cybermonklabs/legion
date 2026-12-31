-- pgmigrate:non-transactional
drop index concurrently if exists public.workflow_task_pull_requests_item;
