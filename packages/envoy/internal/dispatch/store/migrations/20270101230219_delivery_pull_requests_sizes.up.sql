set local lock_timeout = '1s';
alter table public.delivery_pull_requests
    add column changed_files bigint,
    add column size_read_tried_at timestamptz;

do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (changed_files, size_read_tried_at) on public.delivery_pull_requests to dispatch_reader;
    end if;
end
$$;
