set local lock_timeout = '1s';
alter table public.workflow_run_reports add column failed_attempts uuid[];

do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (failed_attempts) on public.workflow_run_reports to dispatch_reader;
    end if;
end
$$;
