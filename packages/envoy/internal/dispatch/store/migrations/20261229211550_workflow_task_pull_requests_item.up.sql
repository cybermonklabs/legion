-- pgmigrate:non-transactional
-- A changed pull request finds the task rows that name it.
create index concurrently if not exists workflow_task_pull_requests_item on public.workflow_task_pull_requests ((lower(repo)), number);
