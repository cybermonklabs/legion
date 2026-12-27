do $$
begin
    drop table public.delivery_frame_reports;
    delete from public.schema_migrations where version = 20261227120000;
end $$;
