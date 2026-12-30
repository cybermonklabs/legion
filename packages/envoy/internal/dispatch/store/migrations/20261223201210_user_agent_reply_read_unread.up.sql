-- The live count matches login and reply_id, not the read row's session_id.
-- Resolve both changed keys at settlement because ancestry can change after the source statement.
create function public.user_agent_unread_reply_read_owed() returns trigger language plpgsql security definer
  set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op <> 'INSERT' then
    perform public.user_agent_unread_owe_seed(old.reply_id, old.login, false, false);
  end if;
  if tg_op <> 'DELETE' then
    perform public.user_agent_unread_owe_seed(new.reply_id, new.login, false, false);
  end if;
  return null;
end;
$$;
revoke execute on function public.user_agent_unread_reply_read_owed() from public;

create trigger user_agent_unread_reply_read_inserted_owed after insert on public.user_agent_reply_read
  for each row execute function public.user_agent_unread_reply_read_owed();

create constraint trigger user_agent_unread_reply_read_inserted_settled after insert on public.user_agent_reply_read
  deferrable initially deferred
  for each row execute function public.kept_values_settle();

create trigger user_agent_unread_reply_read_updated_owed after update of login, reply_id on public.user_agent_reply_read
  for each row when ((old.login, old.reply_id) is distinct from (new.login, new.reply_id))
  execute function public.user_agent_unread_reply_read_owed();

create constraint trigger user_agent_unread_reply_read_updated_settled after update of login, reply_id on public.user_agent_reply_read
  deferrable initially deferred
  for each row when ((old.login, old.reply_id) is distinct from (new.login, new.reply_id))
  execute function public.kept_values_settle();

create trigger user_agent_unread_reply_read_deleted_owed after delete on public.user_agent_reply_read
  for each row execute function public.user_agent_unread_reply_read_owed();

create constraint trigger user_agent_unread_reply_read_deleted_settled after delete on public.user_agent_reply_read
  deferrable initially deferred
  for each row execute function public.kept_values_settle();

create trigger user_agent_unread_reply_read_truncated after truncate on public.user_agent_reply_read
  for each statement execute function public.user_agent_unread_refresh_every_pair();
