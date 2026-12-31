-- pgmigrate:non-transactional
-- Find the launch a standing report accepted without reading its body.
create index concurrently if not exists workflow_run_reports_standing_launch
    on public.workflow_run_reports (issue_key, run_id) include (launch)
    where state in ('accepted', 'applied');
