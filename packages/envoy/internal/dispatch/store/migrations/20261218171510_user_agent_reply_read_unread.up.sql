-- 20261218171510_user_agent_reply_read_unread.up.sql
--
-- Keeps 20261218171506's user_agent_unread in step with user_agent_reply_read
-- (dispatch://INFRA-7293): each reply read by id inserted or deleted (pruned or reset), and a
-- truncate, which counts every pair again (user_agent_unread_refresh_every_pair). Each row
-- trigger is a deferred constraint trigger so the pair's lock in user_agent_unread is taken at
-- commit after every lock the transaction's statements hold. When one statement inserts many rows
-- for the same (login, session_id) pair, the first deferred trigger recounts and stamps xmin/cmin
-- on the row, and later triggers of that statement skip (user_agent_unread_recounted). Functions
-- and triggers alone, in a migration of their own, so its transaction locks user_agent_reply_read
-- alone, in SHARE ROW EXCLUSIVE under pgmigrate.LockTimeout, and reads none of its rows.
create function user_agent_unread_reply_read() returns trigger language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    if public.user_agent_unread_recounted(new.login, new.session_id, new.xmin, new.cmin) then
      return null;
    end if;
    perform public.user_agent_unread_refresh(array[new.login], array[new.session_id]);
  else
    perform public.user_agent_unread_refresh(array[old.login], array[old.session_id]);
  end if;
  return null;
end;
$$;

create constraint trigger user_agent_unread_reply_read_inserted after insert on user_agent_reply_read
  deferrable initially deferred
  for each row execute function user_agent_unread_reply_read();

create constraint trigger user_agent_unread_reply_read_deleted after delete on user_agent_reply_read
  deferrable initially deferred
  for each row execute function user_agent_unread_reply_read();

create trigger user_agent_unread_reply_read_truncated after truncate on user_agent_reply_read
  for each statement execute function user_agent_unread_refresh_every_pair();
