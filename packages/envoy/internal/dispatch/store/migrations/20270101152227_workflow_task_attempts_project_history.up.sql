-- pgmigrate:non-transactional
create index concurrently if not exists workflow_task_attempts_project_history
    on public.workflow_task_attempts ((split_part(issue_key, '-', 1)), issue_key);
