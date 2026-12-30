-- The entries of a queue read, as merge_window_queues holds them.
set local lock_timeout = '3s';
alter table public.merge_bot_queue_reads add column entries jsonb;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (entries) on public.merge_bot_queue_reads to dispatch_reader;
  end if;
end
$$;
