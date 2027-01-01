-- pgmigrate:non-transactional
-- The issue key starts with its project key. A slot can finish before the issue does.
create index concurrently if not exists workflow_task_slots_first_run_history
    on public.workflow_task_slots ((split_part(issue_key, '-', 1)), closed_at desc, issue_key)
    where not cancelled and closed_at is not null;
