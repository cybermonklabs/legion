-- pgmigrate:non-transactional
create index concurrently if not exists workflow_step_order_project_history
    on public.workflow_step_order ((split_part(issue, '-', 1)), issue);
