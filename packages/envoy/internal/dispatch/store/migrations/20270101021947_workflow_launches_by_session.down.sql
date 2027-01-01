-- The previous release asks for no launch by its session.
drop index concurrently if exists public.workflow_run_launches_by_session;
