-- 20261216230250_user_threads_muted.up.sql
--
-- A mute of a Reply thread: a dismissal that the next write by somebody else leaves standing, so
-- a thread a session writes in every few minutes stays out of the person's Inbox until they put
-- it back. A plain dismissal ends at that write (20261105093501), and keeps doing so.
--
-- muted says the row's dismissal is a mute, so it means something only while the row carries a
-- dismissal mark. The route writes it with the mark (inboxMuteThreads, api/inbox_dismiss.go), and
-- user_threads_unmute below ends it whenever the mark ends: a restore of this release clears the
-- mark and the trigger clears the mute with it, and so does a restore by the release before, which
-- serves the same database while this one rolls (cmd/dispatch/README.md, "Database migrations")
-- and knows no mute. Without the trigger a thread that release put back would carry its mute into
-- the Inbox, and user_threads_record would read every later write in it as read. So a row with a
-- mute always carries a mark, which is what lets every read and write take `muted` as it stands.
--
-- user_threads_record is replaced with one change: on a muted row, a write by somebody else keeps
-- dismissed_at and moves read_through to the write, so the row stays out of the Inbox's index
-- (user_threads_inbox, 20261105093502) and out of the unread one (user_threads_unread, 0095),
-- whose stored flag compares replied_at with read_through. replied_at, last_reply_id and version
-- move as on every other row, so the Dismissed view draws the newest write and a mute is held to
-- what the page drew like a dismissal is. The writer's own row is the insert, which touches
-- neither the mark nor the mute, so the person's own reply in a muted thread leaves it muted.
--
-- muted is not null with a constant default, a catalogue write that rewrites no row and reads
-- none: every row written before it reads false, which is every dismissal so far. The alter takes
-- ACCESS EXCLUSIVE on user_threads, held to the commit; the trigger's create needs SHARE ROW
-- EXCLUSIVE on the same table, which that lock already covers, and the function's replacement
-- locks its own catalogue row and no table. So this transaction locks user_threads alone, for the
-- catalogue writes, and every comment, answer and issue message, whose triggers write the table,
-- waits for that and no longer. One transaction for all three, so no write ever runs the new
-- function against a table without the column or the column without the trigger.
alter table user_threads add column muted boolean not null default false;

create function user_threads_unmute() returns trigger language plpgsql as $$
begin
  new.muted := false;
  return new;
end;
$$;

create trigger user_threads_unmute before update of dismissed_at, muted on user_threads
  for each row when (new.dismissed_at is null and new.muted)
  execute function user_threads_unmute();

create or replace function user_threads_record(
  p_thread uuid, p_kind text, p_author_kind text, p_author_id text, p_at timestamptz,
  p_write uuid, p_reply boolean, p_issue text, p_artifact uuid
) returns void language plpgsql as $$
declare
  v_writer text := case when p_author_kind = 'user' then user_threads_login(p_author_id) end;
  v_project text;
begin
  if p_issue is not null then
    select project_key into v_project from issues where key = p_issue;
  elsif p_artifact is not null then
    select project_key into v_project from artifacts where id = p_artifact;
  end if;
  if v_project is null then
    return;
  end if;
  if p_reply then
    update user_threads
    set replied_at = greatest(replied_at, p_at),
        last_reply_id = case when replied_at is null or p_at >= replied_at then p_write else last_reply_id end,
        dismissed_at = case when muted then dismissed_at end,
        read_through = case when muted then greatest(read_through, p_at) else read_through end,
        version = version + 1
    where thread_id = p_thread and login is distinct from v_writer;
  end if;
  if v_writer is not null then
    insert into user_threads (login, thread_id, kind, project_key, issue_key, artifact_id, read_through)
    values (v_writer, p_thread, p_kind, v_project, p_issue,
            case when p_issue is null then p_artifact end, p_at)
    on conflict (login, thread_id) do update
      set read_through = greatest(user_threads.read_through, excluded.read_through);
  end if;
end;
$$;
