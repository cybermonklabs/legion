-- The previous release works with the launch primary key alone.
drop index concurrently if exists public.workflow_run_launches_with_session;
