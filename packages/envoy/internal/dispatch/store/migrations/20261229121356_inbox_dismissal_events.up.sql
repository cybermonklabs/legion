-- The advance or removal of a dismissal clears its event link even when an older server writes the mark.
-- Both nullable columns have no default, so adding them takes ACCESS EXCLUSIVE without rewriting either table.
alter table public.user_threads add column dismissal_event_id bigint;
alter table public.user_agent_thread_dismissed add column dismissal_event_id bigint;

create function public.clear_inbox_dismissal_event() returns trigger
  language plpgsql set search_path = pg_catalog, public, pg_temp as $$
begin
  new.dismissal_event_id := null;
  return new;
end;
$$;

create trigger clear_inbox_dismissal_event before update of dismissed_at on public.user_threads
  for each row when (old.dismissal_event_id is not null and new.dismissed_at is distinct from old.dismissed_at)
  execute function public.clear_inbox_dismissal_event();

create trigger clear_inbox_dismissal_event before update of dismissed_at on public.user_agent_thread_dismissed
  for each row when (old.dismissal_event_id is not null and new.dismissed_at is distinct from old.dismissed_at)
  execute function public.clear_inbox_dismissal_event();

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (dismissal_event_id) on public.user_threads to dispatch_reader;
    grant select (dismissal_event_id) on public.user_agent_thread_dismissed to dispatch_reader;
  end if;
end
$$;
