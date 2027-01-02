alter table going_runs add column claim_alone boolean;

do $$
begin
    if exists (select 1 from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (claim_alone) on public.going_runs to dispatch_reader;
    end if;
end
$$;
