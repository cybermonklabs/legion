-- Keep the release IDs that an import created, even after a person reopens or stops its tasks.
set local lock_timeout = '2s';
alter table public.workflow_task_imports add column stopped_releases jsonb;
