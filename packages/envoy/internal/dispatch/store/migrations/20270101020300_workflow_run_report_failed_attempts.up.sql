-- Keep the original attempts that the settled report failed. Failure rounds can
-- merge the targets of several reports and cannot recover each report's targets.
set local lock_timeout = '3s';
alter table public.workflow_run_reports add column decision_failed_attempts uuid[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (decision_failed_attempts) on public.workflow_run_reports to dispatch_reader;
  end if;
end
$$;
