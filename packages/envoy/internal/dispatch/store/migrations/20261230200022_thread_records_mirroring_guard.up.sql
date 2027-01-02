-- 20261230200022_thread_records_mirroring_guard.up.sql
--
-- What the Inbox does with a comment that the bridge makes from a message (message_comments_make,
-- 20261230200104), which it makes under the mirroring guard (dispatch.mirroring = 'on').
--
-- The thread record. The Inbox needs the comment's thread record as it needs every post's, so
-- user_threads_comment calls user_threads_record under the guard too. The comment is no new reply,
-- since the message's own insert brought the thread back for each person who reads it, so under the
-- guard it passes p_reply false (0095_user_threads.up.sql): the record is kept, and no dismissal is
-- cleared and no reply is counted a second time.
--
-- The dismissal clear. user_agent_comment_thread_dismissed_clear (20261230200007) returns while the
-- guard is on, so a comment made of an old answer clears no dismissal of its conversation. A
-- session's new message clears it through the bridge (write_comment_of_message).
--
-- Each new body is the old one behind one check of the guard, which no build before this one sets,
-- so a write outside the guard records and clears as before, and the release before this one serves
-- on this schema unchanged. `create or replace function` takes no lock on any table. Half a second,
-- shorter than deadlock_timeout, bounds the catalog writes (pgmigrate.RetryLockTimeouts). The rollback
-- is its .down.sql, which puts back each earlier body.
set local lock_timeout = '500ms';

create or replace function user_threads_comment() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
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

create or replace function user_agent_comment_thread_dismissed_clear() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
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
