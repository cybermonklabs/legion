-- How many times the approved change of a plan row was sent. The server counts a try before it sends
-- the change, so a crash between the count and the answer still counts it, and a later claim goes on
-- from there; the third try that fails ends the row as failed. An earlier server beside this one
-- writes rows without the column, and the default counts those as not tried.
-- squawk-ignore prefer-bigint-over-int
alter table going_plan_rows add column tries integer not null default 0;

do $$
begin
    if exists (select 1 from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (tries) on public.going_plan_rows to dispatch_reader;
    end if;
end
$$;
