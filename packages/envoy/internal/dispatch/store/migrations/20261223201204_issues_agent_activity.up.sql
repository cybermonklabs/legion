-- Closing an issue changes open-ask counts even when its ask rows do not change.
-- The ask trigger's shared issue-row lock prevents a concurrent opening from being missed.
create function public.agent_activity_issue_closed_owed() returns trigger language plpgsql security definer
  set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.agent_activity_owe(a.author->>'id', true)
     from public.asks a
    where a.issue_key = new.key and a.state = 'open' and a.author->>'kind' = 'session';
  return null;
end;
$$;
revoke execute on function public.agent_activity_issue_closed_owed() from public;

create trigger agent_activity_issue_closed_owed after update of closed_at on public.issues
  for each row when ((old.closed_at is null) <> (new.closed_at is null))
  execute function public.agent_activity_issue_closed_owed();

create constraint trigger agent_activity_issue_closed_settled after update of closed_at on public.issues
  deferrable initially deferred
  for each row when ((old.closed_at is null) <> (new.closed_at is null))
  execute function public.kept_values_settle();
