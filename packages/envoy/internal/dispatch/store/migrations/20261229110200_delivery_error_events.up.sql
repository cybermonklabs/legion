-- The event that told of an error which an agent reported on a delivery. The agent's words stand in that event, and the
-- delivery holds a general text in their place.
set local lock_timeout = '500ms';

alter table public.message_deliveries add column error_event_id bigint;
alter table public.comment_deliveries add column error_event_id bigint;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (error_event_id) on public.message_deliveries to dispatch_reader;
    grant select (error_event_id) on public.comment_deliveries to dispatch_reader;
  end if;
end
$$;
