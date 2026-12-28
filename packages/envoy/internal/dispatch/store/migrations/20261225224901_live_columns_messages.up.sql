-- messages stores what an undelivered notice took from its sources.
set local lock_timeout = '3s';
alter table public.messages add column undelivered_role text, add column undelivered_event_ids bigint[];

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (undelivered_role, undelivered_event_ids) on public.messages to dispatch_reader;
  end if;
end
$$;
