-- The entries of a queue read, which 20261225190405_delivery_relationships keeps equal to merge_window_queues.
set local lock_timeout = '3s';
alter table public.merge_bot_queue_reads add column entries jsonb;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (entries) on public.merge_bot_queue_reads to dispatch_reader;
  end if;
end
$$;
