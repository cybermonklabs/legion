-- 20261218171508_user_agent_read_unread.up.sql
--
-- Keeps 20261218171506's user_agent_unread in step with user_agent_read (dispatch://INFRA-7293):
-- each read mark written, moved or deleted, and a truncate, which counts every pair again
-- (user_agent_unread_refresh_every_pair). Each row trigger is a deferred
-- constraint trigger so the pair's lock in user_agent_unread is taken at commit after every lock
-- the transaction's statements hold. Functions and triggers alone, in a migration of their own,
-- so its transaction locks user_agent_read alone, in SHARE ROW EXCLUSIVE under
-- pgmigrate.LockTimeout, and reads none of its rows.
create function user_agent_unread_read() returns trigger language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    if public.user_agent_unread_recounted(new.login, new.session_id, new.xmin, new.cmin) then
      return null;
    end if;
    perform public.user_agent_unread_refresh(array[new.login], array[new.session_id]);
  elsif tg_op = 'DELETE' then
    perform public.user_agent_unread_refresh(array[old.login], array[old.session_id]);
  else
    perform public.user_agent_unread_refresh(
      array[old.login, new.login],
      array[old.session_id, new.session_id]
    );
  end if;
  return null;
end;
$$;

create constraint trigger user_agent_unread_read_inserted after insert on user_agent_read
  deferrable initially deferred
  for each row execute function user_agent_unread_read();

create constraint trigger user_agent_unread_read_updated after update of login, session_id, read_through on user_agent_read
  deferrable initially deferred
  for each row when ((old.login, old.session_id, old.read_through)
                     is distinct from (new.login, new.session_id, new.read_through))
  execute function user_agent_unread_read();

create constraint trigger user_agent_unread_read_deleted after delete on user_agent_read
  deferrable initially deferred
  for each row execute function user_agent_unread_read();

create trigger user_agent_unread_read_truncated after truncate on user_agent_read
  for each statement execute function user_agent_unread_refresh_every_pair();
