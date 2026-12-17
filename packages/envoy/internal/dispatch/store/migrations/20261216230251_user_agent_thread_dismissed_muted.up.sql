-- 20261216230251_user_agent_thread_dismissed_muted.up.sql
--
-- A mute of an Agent thread, the Agent half of 20261216230250: a dismissal mark the session's
-- next reply leaves standing. muted says the mark is a mute; a restore deletes the mark, and the
-- mute with it, in this release and in the one before alike, so no row outlives its dismissal.
--
-- user_agent_thread_dismissed_clear (20261105093507) is replaced with one change: a session's
-- reply deletes only the marks that are no mute, and marks itself read, by its id, for each person
-- whose mark on the root is one (user_agent_reply_read, as a Dismiss marks the replies it drew).
-- Leaving the mark is what keeps the thread out of the Inbox, whose reads leave a marked root out
-- without reading its thread (api/replies_agent.go, myAgentDismissedRoot). Marking the reply read
-- is what keeps it unread nowhere else: the Agents page's count and the conversation window read
-- every session reply under the person's roots whatever their marks (unreadDirectRepliesCTE), and
-- the Dismissed view's row counts the thread's unread replies, so a reply left unread there would
-- count in both.
--
-- The row goes under the session the root was sent to, as every writer of user_agent_reply_read
-- names it (api/inbox_read.go, inboxReadMarkAgentReplies) and as the prune of the rows that
-- session's read mark passes reads it (api/state.go, pruneAgentReplies). Its key is the reply's
-- own id, which no other transaction can see before this one commits, so the insert waits on
-- nothing and takes no step of the Inbox's lock order (markInboxReadThreads, api/inbox_read.go).
-- The root's target is read in the statement that takes the root `for key share`, which is what
-- still orders this trigger against a Dismiss or a Mute of the root (20261105093507 says why that
-- level): a Mute that took the root first makes this reply wait, and the reply then reads the
-- committed mute and keeps it.
--
-- muted is not null with a constant default, a catalogue write that rewrites no row and reads
-- none: every mark written before it reads false, which is every dismissal so far. The alter takes
-- ACCESS EXCLUSIVE on user_agent_thread_dismissed, held to the commit, and the function's
-- replacement locks its own catalogue row and no table, so a session's reply, whose trigger reads
-- this table, waits for the catalogue write alone. One transaction for both, so no reply runs the
-- new function against a table without the column.
alter table user_agent_thread_dismissed add column muted boolean not null default false;

create or replace function user_agent_thread_dismissed_clear() returns trigger language plpgsql as $$
declare
  v_root uuid := new.id;
  v_parent uuid := new.in_reply_to;
  v_depth integer := 0;
  v_target text;
begin
  -- A root is dismissed by the person who sent it; a root's own insert can clear nothing, and a
  -- write by anyone but the session leaves the mark where it is.
  if new.in_reply_to is null or new.author->>'kind' <> 'session' then
    return null;
  end if;
  while v_parent is not null and v_depth < 64 loop
    v_root := v_parent;
    select in_reply_to into v_parent from messages where id = v_root;
    v_depth := v_depth + 1;
  end loop;
  select target into v_target from messages where id = v_root for key share;
  insert into user_agent_reply_read (login, session_id, reply_id)
  select d.login, substr(v_target, length('session:') + 1), new.id
  from user_agent_thread_dismissed d
  where d.message_id = v_root and d.muted
  order by d.login
  on conflict do nothing;
  delete from user_agent_thread_dismissed where message_id = v_root and not muted;
  return null;
end;
$$;
