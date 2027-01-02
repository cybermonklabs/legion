alter table going_runs add column copied_repositories text[];

do $$
begin
    if exists (select 1 from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (copied_repositories) on public.going_runs to dispatch_reader;
    end if;
end
$$;
