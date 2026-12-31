-- Deferred settlement keeps derived pair locks after every source-statement lock.
create function public.user_agent_unread_read_owed() returns trigger language plpgsql security definer
  set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'INSERT' then
    perform public.user_agent_unread_owe(new.login, new.session_id);
  elsif tg_op = 'DELETE' then
    perform public.user_agent_unread_owe(old.login, old.session_id);
  else
    perform public.user_agent_unread_owe(old.login, old.session_id);
    perform public.user_agent_unread_owe(new.login, new.session_id);
  end if;
  return null;
end;
$$;
revoke execute on function public.user_agent_unread_read_owed() from public;

create trigger user_agent_unread_read_inserted_owed after insert on public.user_agent_read
  for each row execute function public.user_agent_unread_read_owed();

create constraint trigger user_agent_unread_read_inserted_settled after insert on public.user_agent_read
  deferrable initially deferred
  for each row execute function public.kept_values_settle();

create trigger user_agent_unread_read_updated_owed after update of login, session_id, read_through on public.user_agent_read
  for each row when ((old.login, old.session_id, old.read_through)
                     is distinct from (new.login, new.session_id, new.read_through))
  execute function public.user_agent_unread_read_owed();

create constraint trigger user_agent_unread_read_updated_settled after update of login, session_id, read_through on public.user_agent_read
  deferrable initially deferred
  for each row when ((old.login, old.session_id, old.read_through)
                     is distinct from (new.login, new.session_id, new.read_through))
  execute function public.kept_values_settle();

create trigger user_agent_unread_read_deleted_owed after delete on public.user_agent_read
  for each row execute function public.user_agent_unread_read_owed();

create constraint trigger user_agent_unread_read_deleted_settled after delete on public.user_agent_read
  deferrable initially deferred
  for each row execute function public.kept_values_settle();

create trigger user_agent_unread_read_truncated after truncate on public.user_agent_read
  for each statement execute function public.user_agent_unread_refresh_every_pair();
