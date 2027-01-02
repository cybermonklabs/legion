set local lock_timeout = '1s';
alter table public.workflow_run_reports drop column failed_attempts;
