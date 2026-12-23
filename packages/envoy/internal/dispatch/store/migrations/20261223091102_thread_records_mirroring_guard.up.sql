-- 20261223091102_thread_records_mirroring_guard.up.sql
--
-- The Inbox's triggers under the mirroring guard (dispatch.mirroring = 'on', 20261223091100).
--
-- The thread record. The mirror writes the twin of a moved post, a comment from a message or a
-- message from a comment, under the guard, and the Inbox needs that twin's thread record as it needs
-- every post's, so user_threads_comment and user_threads_message keep calling user_threads_record
-- under the guard; but the twin is no new reply, since the writer's own post already brought the
-- thread back for each person who reads it, so under the guard they pass p_reply false
-- (0095_user_threads.up.sql): the record is kept, and no dismissal is cleared and no reply is counted
-- a second time.
--
-- The dismissal clears. user_agent_thread_dismissed_clear (20261105093507) and its twin on comments,
-- user_agent_comment_thread_dismissed_clear (20261223091012), return while the guard is on, so
-- neither the copy nor the mirror clears a person's dismissal of a moved thread: a session's reply
-- clears its own side's mark in its own transaction, and the pair of the dismissal tables carries
-- that delete to the other side.
--
-- Each new body is the old one behind one check of the guard, which no build before this one sets,
-- so a write outside the guard records and clears as before, and the release before this one serves
-- on this schema unchanged. `create or replace function` takes no lock on any table. Half a second,
-- shorter than deadlock_timeout, bounds the catalog writes (internal/pgmigrate/doc.go). The rollback
-- is its .down.sql, which puts back each earlier body.
set local lock_timeout = '500ms';

create or replace function user_threads_comment() returns trigger language plpgsql as $$
begin
  perform public.user_threads_record(
    coalesce(new.ask_id, new.reply_to, new.id),
    case when new.ask_id is not null then 'ask' else 'comment' end,
    new.author->>'kind', new.author->>'id', new.created_at, new.id,
    pg_catalog.current_setting('dispatch.mirroring', true) is distinct from 'on',
    new.issue_key, new.artifact_id
  );
  return null;
end;
$$;

create or replace function user_threads_message() returns trigger language plpgsql as $$
declare
  v_root uuid := new.id;
  v_parent uuid := new.in_reply_to;
  v_depth integer := 0;
begin
  if new.issue_key is null then
    return null;
  end if;
  while v_parent is not null and v_depth < 64 loop
    v_root := v_parent;
    select in_reply_to into v_parent from public.messages where id = v_root;
    v_depth := v_depth + 1;
  end loop;
  perform public.user_threads_record(
    v_root, 'message', new.author->>'kind', new.author->>'id', new.created_at, new.id,
    pg_catalog.current_setting('dispatch.mirroring', true) is distinct from 'on',
    new.issue_key, null
  );
  return null;
end;
$$;

create or replace function user_agent_thread_dismissed_clear() returns trigger language plpgsql as $$
declare
  v_root uuid := new.id;
  v_parent uuid := new.in_reply_to;
  v_depth integer := 0;
begin
  -- A root is dismissed by the person who sent it; a root's own insert can clear nothing, and a
  -- write by anyone but the session leaves the mark where it is.
  if new.in_reply_to is null or new.author->>'kind' <> 'session'
     or pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
  while v_parent is not null and v_depth < 64 loop
    v_root := v_parent;
    select in_reply_to into v_parent from public.messages where id = v_root;
    v_depth := v_depth + 1;
  end loop;
  perform 1 from public.messages where id = v_root for key share;
  delete from public.user_agent_thread_dismissed where message_id = v_root;
  return null;
end;
$$;

create or replace function user_agent_comment_thread_dismissed_clear() returns trigger language plpgsql as $$
declare
  v_root uuid := new.reply_to;
  v_parent uuid;
  v_depth integer := 0;
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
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
