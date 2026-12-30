-- Older builds and direct SQL writers need the same ancestry guards as current handlers.
-- A changed key preserves its old chain and publishes its new id for reads of an absent message.
create function public.user_agent_unread_messages_owed() returns trigger language plpgsql security definer
  set search_path = pg_catalog, public, pg_temp as $$
declare
  v_moved boolean;
begin
  perform public.kept_values_owed_ready();
  if tg_op = 'INSERT' then
    insert into pg_temp.user_agent_unread_parents (node, parent, inserted) values (new.id, null, true)
      on conflict (node) do nothing;
    perform public.user_agent_unread_owe_seed(new.in_reply_to, '', false, false);
    perform public.user_agent_unread_owe_seed(new.id, '', false, true);
    return null;
  end if;
  if tg_op = 'DELETE' then
    v_moved := true;
  else
    v_moved := (old.id, old.author, old.in_reply_to, old.target, old.issue_key)
               is distinct from (new.id, new.author, new.in_reply_to, new.target, new.issue_key);
  end if;
  perform public.user_agent_unread_owe(pair.login, pair.session_id)
     from public.user_agent_unread_pair_of(old.in_reply_to, old.issue_key, old.target, old.author) pair;
  if v_moved then
    insert into pg_temp.user_agent_unread_parents (node, parent, inserted) values (old.id, old.in_reply_to, false)
      on conflict (node) do nothing;
    perform public.user_agent_unread_owe_seed(old.id, '', true, true);
    perform public.user_agent_unread_owe_seed(old.in_reply_to, '', true, false);
  end if;
  if tg_op = 'UPDATE' then
    if old.id is distinct from new.id then
      insert into pg_temp.user_agent_unread_parents (node, parent, inserted) values (new.id, null, true)
        on conflict (node) do nothing;
      perform public.user_agent_unread_owe_seed(new.id, '', false, true);
    end if;
    perform public.user_agent_unread_owe_seed(new.id, '', v_moved, false);
    if v_moved then
      perform public.user_agent_unread_owe_seed(new.in_reply_to, '', true, false);
    end if;
  end if;
  return null;
end;
$$;
revoke execute on function public.user_agent_unread_messages_owed() from public;

create function public.user_agent_unread_messages_truncated() returns trigger language plpgsql security definer
  set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.priority_members_trigger_lock('user_agent_unread_messages_truncated', false);
  delete from public.user_agent_unread;
  return null;
end;
$$;
revoke execute on function public.user_agent_unread_messages_truncated() from public;

create trigger user_agent_unread_message_inserted_owed after insert on public.messages
  for each row when (new.in_reply_to is not null)
  execute function public.user_agent_unread_messages_owed();

create constraint trigger user_agent_unread_message_inserted_settled after insert on public.messages
  deferrable initially deferred
  for each row when (new.in_reply_to is not null)
  execute function public.kept_values_settle();

create trigger user_agent_unread_message_updated_owed after update of id, created_at, author, in_reply_to, target, issue_key on public.messages
  for each row when ((old.id, old.created_at, old.author, old.in_reply_to, old.target, old.issue_key)
                     is distinct from (new.id, new.created_at, new.author, new.in_reply_to, new.target, new.issue_key))
  execute function public.user_agent_unread_messages_owed();

create constraint trigger user_agent_unread_message_updated_settled after update of id, created_at, author, in_reply_to, target, issue_key on public.messages
  deferrable initially deferred
  for each row when ((old.id, old.created_at, old.author, old.in_reply_to, old.target, old.issue_key)
                     is distinct from (new.id, new.created_at, new.author, new.in_reply_to, new.target, new.issue_key))
  execute function public.kept_values_settle();

create trigger user_agent_unread_message_deleted_owed after delete on public.messages
  for each row execute function public.user_agent_unread_messages_owed();

create constraint trigger user_agent_unread_message_deleted_settled after delete on public.messages
  deferrable initially deferred
  for each row execute function public.kept_values_settle();

create trigger user_agent_unread_messages_truncated after truncate on public.messages
  for each statement execute function public.user_agent_unread_messages_truncated();
