alter table merge_window_repairs
    add column mergeability_owed_at timestamptz;

do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (mergeability_owed_at) on merge_window_repairs to dispatch_reader;
    end if;
end
$$;
