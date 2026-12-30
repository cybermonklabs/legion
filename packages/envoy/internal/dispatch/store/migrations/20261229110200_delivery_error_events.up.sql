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

-- A kept list of comments is read again once other people may read the words of such an error.
create function public.comment_error_event_restamped() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  update public.comment_deliveries set error_event_id = new.id
    where comment_id = case when new.payload ->> 'comment_id' ~ '^[0-9a-f-]{36}$' then (new.payload ->> 'comment_id')::uuid end
      and error_event_id = new.id;
  return null;
end
$$;
revoke all on function public.comment_error_event_restamped() from public;
create trigger comment_error_event_restamped after update on public.events
  for each row when (new.type = 'comment.delivery' and new.copied_project_keys is distinct from old.copied_project_keys)
  execute function public.comment_error_event_restamped();
