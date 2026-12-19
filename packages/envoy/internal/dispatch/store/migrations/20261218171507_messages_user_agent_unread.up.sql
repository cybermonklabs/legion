-- 20261218171507_messages_user_agent_unread.up.sql
--
-- Keeps 20261218171506's user_agent_unread in step with messages (dispatch://INFRA-7293): each
-- session reply inserted under a person's direct root, each update of created_at, author,
-- in_reply_to, target or issue_key, each delete of a direct root or reply, and a truncate, whose
-- statement trigger takes priority_members_lock before it clears the table, as kept_values_settle
-- does before its first kept row (20261218171501).
-- Triggers rather than writes in Go handlers for 20261218171502's reason: pods of the release
-- before this one write messages during a rolling deploy, the end-to-end seed updates created_at
-- and deletes messages directly, and tests insert rows in bare SQL.
--
-- Each row write fires two triggers with one `when` condition, as 20261218171502's do: the
-- immediate one owes a count to the pair the row counts for before and after the write
-- (user_agent_unread_owe), and the one deferred to the commit settles them, so the pair's row lock
-- in user_agent_unread is taken after every lock the transaction's statements took, and a
-- statement that inserts many replies of one pair owes it one count. Every deleted reply fires,
-- whoever wrote it, not only a session's: in_reply_to's foreign key (0013, no action) lets a reply
-- go only with its descendants, and the walk up from a deleted reply whose parent the same
-- statement deleted finds no root, so the pair is owed by the topmost deleted message of the
-- subtree, whose parent is still there (or which is the root), and that one may be a person's own
-- reply above the session's.
--
-- Functions and triggers alone, in a migration of their own, so its transaction locks messages
-- alone: create trigger takes SHARE ROW EXCLUSIVE on messages under pgmigrate.LockTimeout and
-- reads none of its rows.
create function user_agent_unread_messages_owed() returns trigger language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    perform public.user_agent_unread_owe(pair.login, pair.session_id)
       from public.user_agent_unread_root_pair(new.in_reply_to) pair;
  elsif tg_op = 'DELETE' then
    perform public.user_agent_unread_owe(pair.login, pair.session_id)
       from public.user_agent_unread_pair_of(old.in_reply_to, old.issue_key, old.target, old.author) pair;
  else
    perform public.user_agent_unread_owe(pair.login, pair.session_id)
       from public.user_agent_unread_pair_of(old.in_reply_to, old.issue_key, old.target, old.author) pair;
    perform public.user_agent_unread_owe(pair.login, pair.session_id)
       from public.user_agent_unread_pair_of(new.in_reply_to, new.issue_key, new.target, new.author) pair;
  end if;
  return null;
end;
$$;

create function user_agent_unread_messages_truncated() returns trigger language plpgsql as $$
begin
  perform public.priority_members_lock_shared();
  delete from public.user_agent_unread;
  return null;
end;
$$;

create trigger user_agent_unread_message_inserted_owed after insert on messages
  for each row when (new.in_reply_to is not null and new.author->>'kind' = 'session')
  execute function user_agent_unread_messages_owed();

create constraint trigger user_agent_unread_message_inserted_settled after insert on messages
  deferrable initially deferred
  for each row when (new.in_reply_to is not null and new.author->>'kind' = 'session')
  execute function kept_values_settle();

create trigger user_agent_unread_message_updated_owed after update of created_at, author, in_reply_to, target, issue_key on messages
  for each row when ((old.created_at, old.author, old.in_reply_to, old.target, old.issue_key)
                     is distinct from (new.created_at, new.author, new.in_reply_to, new.target, new.issue_key))
  execute function user_agent_unread_messages_owed();

create constraint trigger user_agent_unread_message_updated_settled after update of created_at, author, in_reply_to, target, issue_key on messages
  deferrable initially deferred
  for each row when ((old.created_at, old.author, old.in_reply_to, old.target, old.issue_key)
                     is distinct from (new.created_at, new.author, new.in_reply_to, new.target, new.issue_key))
  execute function kept_values_settle();

create trigger user_agent_unread_message_deleted_owed after delete on messages
  for each row when ((old.in_reply_to is null and old.issue_key is null and old.target like 'session:%' and old.author->>'kind' = 'user')
                     or old.in_reply_to is not null)
  execute function user_agent_unread_messages_owed();

create constraint trigger user_agent_unread_message_deleted_settled after delete on messages
  deferrable initially deferred
  for each row when ((old.in_reply_to is null and old.issue_key is null and old.target like 'session:%' and old.author->>'kind' = 'user')
                     or old.in_reply_to is not null)
  execute function kept_values_settle();

create trigger user_agent_unread_messages_truncated after truncate on messages
  for each statement execute function user_agent_unread_messages_truncated();
