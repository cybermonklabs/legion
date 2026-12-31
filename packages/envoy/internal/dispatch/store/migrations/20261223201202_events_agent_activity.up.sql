-- Source triggers cover every writer, including older builds during rolling releases.
create function public.agent_activity_events_owed() returns trigger language plpgsql security definer
  set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'INSERT' then
    perform public.agent_activity_owe(new.actor->>'id', false);
  elsif tg_op = 'DELETE' then
    perform public.agent_activity_owe(old.actor->>'id', true);
  else
    perform public.agent_activity_owe(case when old.actor->>'kind' = 'session' then old.actor->>'id' end, true);
    perform public.agent_activity_owe(case when new.actor->>'kind' = 'session' then new.actor->>'id' end, true);
  end if;
  return null;
end;
$$;
revoke execute on function public.agent_activity_events_owed() from public;

create function public.agent_activity_events_truncated() returns trigger language plpgsql security definer
  set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.priority_members_trigger_lock('agent_activity_events_truncated', false);
  perform public.agent_activity_refresh(array(select session_id from public.agent_activity where last_activity is not null));
  return null;
end;
$$;
revoke execute on function public.agent_activity_events_truncated() from public;

create trigger agent_activity_event_written_owed after insert on public.events
  for each row when (new.actor->>'kind' = 'session')
  execute function public.agent_activity_events_owed();

create constraint trigger agent_activity_event_written_settled after insert on public.events
  deferrable initially deferred
  for each row when (new.actor->>'kind' = 'session')
  execute function public.kept_values_settle();

create trigger agent_activity_event_moved_owed after update of created_at, actor on public.events
  for each row when ((old.actor->>'kind' = 'session' or new.actor->>'kind' = 'session')
                     and (old.created_at, old.actor) is distinct from (new.created_at, new.actor))
  execute function public.agent_activity_events_owed();

create constraint trigger agent_activity_event_moved_settled after update of created_at, actor on public.events
  deferrable initially deferred
  for each row when ((old.actor->>'kind' = 'session' or new.actor->>'kind' = 'session')
                     and (old.created_at, old.actor) is distinct from (new.created_at, new.actor))
  execute function public.kept_values_settle();

create trigger agent_activity_event_deleted_owed after delete on public.events
  for each row when (old.actor->>'kind' = 'session')
  execute function public.agent_activity_events_owed();

create constraint trigger agent_activity_event_deleted_settled after delete on public.events
  deferrable initially deferred
  for each row when (old.actor->>'kind' = 'session')
  execute function public.kept_values_settle();

create trigger agent_activity_events_truncated after truncate on public.events
  for each statement execute function public.agent_activity_events_truncated();
