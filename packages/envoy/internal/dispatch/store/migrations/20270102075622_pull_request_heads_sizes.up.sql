set local lock_timeout = '1s';
alter table public.pull_request_heads
    add column file_counts bigint[],
    add column file_counts_head_sha text,
    add column file_counts_base_ref text,
    add column file_counts_read_at timestamptz,
    add column pull_created_at timestamptz,
    add column size_read_tried_at timestamptz;

do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (file_counts, file_counts_head_sha, file_counts_base_ref, file_counts_read_at, pull_created_at, size_read_tried_at) on public.pull_request_heads to dispatch_reader;
    end if;
end
$$;
