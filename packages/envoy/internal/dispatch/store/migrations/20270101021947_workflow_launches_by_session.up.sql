-- pgmigrate:non-transactional
-- Find the task launches of a session, which its worker asks for with no issue and no run.
create index concurrently if not exists workflow_run_launches_by_session
    on public.workflow_run_launches (session) where session <> '';
