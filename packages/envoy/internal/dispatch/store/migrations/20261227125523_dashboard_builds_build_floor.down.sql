do $$
begin
    set local lock_timeout = '500ms';
    alter table public.dashboard_builds
        drop column build_floor;
    delete from public.schema_migrations where version = 20261227125523;
end $$;
