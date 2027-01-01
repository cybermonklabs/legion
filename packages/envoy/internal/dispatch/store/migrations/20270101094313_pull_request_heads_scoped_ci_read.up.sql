-- Scoped whole CI reads, one per repository: a jsonb object keyed by the lowercased repository,
-- each entry carrying its head, its own request count and, once answered, the webhook watermark
-- that the automatic read covered. The read role reads both columns, as it reads the table's
-- others (20261224052013_dispatch_reader_columns).
set local lock_timeout = '3s';
alter table pull_request_heads
    add column ci_read_whole_scoped jsonb,
    add column ci_fork_repair jsonb;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (ci_read_whole_scoped, ci_fork_repair) on public.pull_request_heads to dispatch_reader;
  end if;
end
$$;
