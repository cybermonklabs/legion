-- An ask and an issue close must serialize before either transaction counts open asks.
-- Older builds and direct SQL writers need the same issue-row guard as current handlers.
create function public.agent_activity_asks_owed() returns trigger language plpgsql security definer
  set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op <> 'DELETE' then
    if new.state = 'open' and new.issue_key is not null then
      perform 1 from public.issues where key = new.issue_key for share;
    end if;
  end if;
  if tg_op = 'INSERT' then
    perform public.agent_activity_owe(new.author->>'id', true);
  elsif tg_op = 'DELETE' then
    perform public.agent_activity_owe(old.author->>'id', true);
  else
    perform public.agent_activity_owe(case when old.author->>'kind' = 'session' then old.author->>'id' end, true);
    perform public.agent_activity_owe(case when new.author->>'kind' = 'session' then new.author->>'id' end, true);
  end if;
  return null;
end;
$$;
revoke execute on function public.agent_activity_asks_owed() from public;

create function public.agent_activity_asks_truncated() returns trigger language plpgsql security definer
  set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.priority_members_trigger_lock('agent_activity_asks_truncated', false);
  perform public.agent_activity_refresh(array(select session_id from public.agent_activity where open_asks <> 0));
  return null;
end;
$$;
revoke execute on function public.agent_activity_asks_truncated() from public;

create trigger agent_activity_ask_opened_owed after insert on public.asks
  for each row when (new.author->>'kind' = 'session' and new.state = 'open')
  execute function public.agent_activity_asks_owed();

create constraint trigger agent_activity_ask_opened_settled after insert on public.asks
  deferrable initially deferred
  for each row when (new.author->>'kind' = 'session' and new.state = 'open')
  execute function public.kept_values_settle();

create trigger agent_activity_ask_changed_owed after update of state, author, issue_key on public.asks
  for each row when (((old.author->>'kind' = 'session' and old.state = 'open')
                      or (new.author->>'kind' = 'session' and new.state = 'open'))
                     and (old.state, old.author, old.issue_key) is distinct from (new.state, new.author, new.issue_key))
  execute function public.agent_activity_asks_owed();

create constraint trigger agent_activity_ask_changed_settled after update of state, author, issue_key on public.asks
  deferrable initially deferred
  for each row when (((old.author->>'kind' = 'session' and old.state = 'open')
                      or (new.author->>'kind' = 'session' and new.state = 'open'))
                     and (old.state, old.author, old.issue_key) is distinct from (new.state, new.author, new.issue_key))
  execute function public.kept_values_settle();

create trigger agent_activity_ask_deleted_owed after delete on public.asks
  for each row when (old.author->>'kind' = 'session' and old.state = 'open')
  execute function public.agent_activity_asks_owed();

create constraint trigger agent_activity_ask_deleted_settled after delete on public.asks
  deferrable initially deferred
  for each row when (old.author->>'kind' = 'session' and old.state = 'open')
  execute function public.kept_values_settle();

create trigger agent_activity_asks_truncated after truncate on public.asks
  for each statement execute function public.agent_activity_asks_truncated();
