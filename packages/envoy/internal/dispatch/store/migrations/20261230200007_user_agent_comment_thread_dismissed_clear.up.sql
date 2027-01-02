-- 20261230200007_user_agent_comment_thread_dismissed_clear.up.sql
--
-- A session's reply in a direct conversation whose root is a comment brings the conversation back
-- to the Inbox of each person who dismissed it: the trigger deletes every mark of its root
-- (20261230200006) in the reply's own transaction, as user_agent_thread_dismissed_clear
-- (20261105093507) does for a conversation whose root is a message, so a mark existing is what
-- "dismissed" means and no read compares two times. It fires on a session's reply that names the
-- session of a direct conversation, and on nothing else: the person's own reply leaves the mark,
-- as it leaves a message thread's, and a comment of an issue or of a document has no mark here.
--
-- The root is found up reply_to, which holds the thread's head on a comment the API writes and its
-- parent on one a trigger carried from the message side; the walk stops at 64, as the message
-- trigger's does. The root is taken `for key share` before the delete, which orders this trigger
-- against a dismiss that takes the same root `for update` before it writes a mark, by the reasons
-- 20261105093507 sets out: a dismiss that took the root first makes this reply wait and then sees
-- its mark deleted, and a reply that holds the root first makes the dismiss wait, and that dismiss
-- then sees this reply and writes no mark. `for key share` is the level a reply's own foreign key
-- already holds on its parent, so asking for it upgrades nothing.
--
-- `create function` takes no lock on any table, and `create trigger ... after insert on comments`
-- takes SHARE ROW EXCLUSIVE on comments, which holds every write of comments and no read for the
-- moment of the catalog write, and reads no row. Half a second, shorter than deadlock_timeout,
-- makes this migration give up first with 55P03, having applied nothing, and the runner tries it
-- again within its retry budget (pgmigrate.RetryLockTimeouts). The release before this one writes no
-- comment that names a direct conversation, so the trigger never fires for its writes. Rolling
-- back past it is an image rollback alone.
set local lock_timeout = '500ms';

create function user_agent_comment_thread_dismissed_clear() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  v_root uuid := new.reply_to;
  v_parent uuid;
  v_depth integer := 0;
begin
  select reply_to into v_parent from public.comments where id = v_root;
  while v_parent is not null and v_depth < 64 loop
    v_root := v_parent;
    select reply_to into v_parent from public.comments where id = v_root;
    v_depth := v_depth + 1;
  end loop;
  perform 1 from public.comments where id = v_root for key share;
  delete from public.user_agent_comment_thread_dismissed where comment_id = v_root;
  return null;
end;
$$;
revoke execute on function public.user_agent_comment_thread_dismissed_clear() from public;

create trigger user_agent_comment_thread_dismissed_clear after insert on comments
  for each row
  when (new.reply_to is not null and new.direct_session_id is not null and new.author->>'kind' = 'session')
  execute function user_agent_comment_thread_dismissed_clear();
