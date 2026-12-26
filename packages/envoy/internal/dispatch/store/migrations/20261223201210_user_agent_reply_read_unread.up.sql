-- 20261223201210_user_agent_reply_read_unread.up.sql
--
-- Keeps 20261223201206's user_agent_unread in step with user_agent_reply_read: each reply read by
-- id inserted or deleted (pruned or reset), and a truncate, which counts every pair again
-- (user_agent_unread_refresh_every_pair). Each row write fires two triggers, as 20261223201207's
-- do: the immediate one owes the row's reply as a seed with the row's login
-- (user_agent_unread_owe_seed), and the one deferred to the commit settles it
-- (kept_values_settle), which resolves the reply's root then, takes its guard shared and counts
-- its pair, so a statement that writes many rows of one pair owes it one count. Where the reply is
-- not there, it takes the guard of the reply's own id exclusive instead, which a transaction
-- inserting it takes shared (user_agent_unread_discovered).
--
-- A row moves the count of one pair: the pair of its reply's direct root, where that pair's login
-- is the row's. The walk (user_agent_unread_count, as unreadDirectRepliesCTE) matches a reply read
-- by id on its login and its reply_id alone, whatever session_id the row names, and a reply sits
-- under one root, so the row moves no other pair's count: not even its own (login, session_id),
-- unless that is the root's pair. A session's reply under a person's message to another session (a
-- successor's, which keeps its parent's target) is read by id under the session that wrote it, and
-- counts for the pair of the message it answers. The root is resolved at the commit rather than at
-- the statement, since a change of the reply's ancestry can commit between the two.
--
-- Functions and triggers alone, in a migration of their own, so its transaction locks
-- user_agent_reply_read alone, in SHARE ROW EXCLUSIVE under pgmigrate.LockTimeout, and reads none
-- of its rows.
create function user_agent_unread_reply_read_owed() returns trigger language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    perform public.user_agent_unread_owe_seed(new.reply_id, new.login, false, false);
  else
    perform public.user_agent_unread_owe_seed(old.reply_id, old.login, false, false);
  end if;
  return null;
end;
$$;

create trigger user_agent_unread_reply_read_inserted_owed after insert on user_agent_reply_read
  for each row execute function user_agent_unread_reply_read_owed();

create constraint trigger user_agent_unread_reply_read_inserted_settled after insert on user_agent_reply_read
  deferrable initially deferred
  for each row execute function kept_values_settle();

create trigger user_agent_unread_reply_read_deleted_owed after delete on user_agent_reply_read
  for each row execute function user_agent_unread_reply_read_owed();

create constraint trigger user_agent_unread_reply_read_deleted_settled after delete on user_agent_reply_read
  deferrable initially deferred
  for each row execute function kept_values_settle();

create trigger user_agent_unread_reply_read_truncated after truncate on user_agent_reply_read
  for each statement execute function user_agent_unread_refresh_every_pair();
