-- pgmigrate:non-transactional
-- Read native attempt keys in displayed task order before loading their bodies.
create index concurrently if not exists workflow_task_attempts_step_prefix
    on public.workflow_task_attempts (issue_key, task_id, started_at, id)
    where plan_id <> '';
