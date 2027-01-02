-- retired_at is the time at which Dispatch let a start go. It is null for a start that an older build let go:
-- nothing kept that time. ended_at stays what the daemon proved of the worker's end, and a reader of a run takes
-- it before this one.
set local lock_timeout = '3s';
alter table public.workflow_run_launches add column retired_at timestamptz;

do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (retired_at) on public.workflow_run_launches to dispatch_reader;
    end if;
end
$$;
