-- pgmigrate:non-transactional
-- Test whether the selected launch has a session without reading the launch body.
create index concurrently if not exists workflow_run_launches_with_session
    on public.workflow_run_launches (issue_key, run_id, launch) where session <> '';
