-- 20261218171509_user_agent_state_unread.up.sql
--
-- Keeps 20261218171506's user_agent_unread in step with user_agent_state (dispatch://INFRA-7293):
-- each Clear written, moved or deleted, and a truncate, which counts every pair again
-- (user_agent_unread_refresh_every_pair). Each row write fires two triggers, as 20261218171507's
-- do: the immediate one owes the Clear's pair a count, before and after the write, and the one
-- deferred to the commit settles it, so the pair's lock in user_agent_unread is taken at commit
-- after every lock the transaction's statements hold. Functions and triggers alone, in a migration
-- of its own, so its transaction locks user_agent_state alone, in SHARE ROW EXCLUSIVE under
-- pgmigrate.LockTimeout, and reads none of its rows.
create function user_agent_unread_state_owed() returns trigger language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    perform public.user_agent_unread_owe(lower(new.login), new.session_id);
  elsif tg_op = 'DELETE' then
    perform public.user_agent_unread_owe(lower(old.login), old.session_id);
  else
    perform public.user_agent_unread_owe(lower(old.login), old.session_id);
    perform public.user_agent_unread_owe(lower(new.login), new.session_id);
  end if;
  return null;
end;
$$;

create trigger user_agent_unread_state_inserted_owed after insert on user_agent_state
  for each row execute function user_agent_unread_state_owed();

create constraint trigger user_agent_unread_state_inserted_settled after insert on user_agent_state
  deferrable initially deferred
  for each row execute function kept_values_settle();

create trigger user_agent_unread_state_updated_owed after update of login, session_id, cleared_before on user_agent_state
  for each row when ((old.login, old.session_id, old.cleared_before)
                     is distinct from (new.login, new.session_id, new.cleared_before))
  execute function user_agent_unread_state_owed();

create constraint trigger user_agent_unread_state_updated_settled after update of login, session_id, cleared_before on user_agent_state
  deferrable initially deferred
  for each row when ((old.login, old.session_id, old.cleared_before)
                     is distinct from (new.login, new.session_id, new.cleared_before))
  execute function kept_values_settle();

create trigger user_agent_unread_state_deleted_owed after delete on user_agent_state
  for each row execute function user_agent_unread_state_owed();

create constraint trigger user_agent_unread_state_deleted_settled after delete on user_agent_state
  deferrable initially deferred
  for each row execute function kept_values_settle();

create trigger user_agent_unread_state_truncated after truncate on user_agent_state
  for each statement execute function user_agent_unread_refresh_every_pair();
