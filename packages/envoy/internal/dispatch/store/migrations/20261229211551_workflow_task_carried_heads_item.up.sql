-- pgmigrate:non-transactional
-- A changed pull request finds the task rows that name it.
create index concurrently if not exists workflow_task_carried_heads_item on public.workflow_task_carried_heads ((lower(repository)), pull_request);
