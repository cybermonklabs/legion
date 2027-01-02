-- pgmigrate:non-transactional
create index concurrently if not exists workflow_task_slots_project_history
    on public.workflow_task_slots ((split_part(issue_key, '-', 1)), issue_key)
    where not cancelled;
