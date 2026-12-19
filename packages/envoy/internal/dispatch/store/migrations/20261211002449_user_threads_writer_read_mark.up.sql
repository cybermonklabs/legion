-- 20261211002449_user_threads_writer_read_mark.up.sql
--
-- A person's own answer or issue message moves their read mark of its thread to the time before
-- the write waited for its owner lock, and no longer to the row's own time. Until now the asks
-- trigger (0096) and the messages trigger (0095's user_threads_message) moved it to the answer's
-- `at` and the message's created_at.
--
-- Why. A write now waits for its owner lock before its transaction begins (store.Pool.BeginHolding),
-- so the row's own time, its transaction's now(), which its event's created_at shares, is later
-- than every reply that committed while the write waited. A mark moved to that time would mark
-- such a reply read for a writer who never saw it. While the wait was inside the transaction, the
-- transaction's now() came before the wait, so the row's own time was that mark. The write now
-- reads the database's time before its wait, outside its transaction, and names it in its
-- transaction as the setting dispatch.answer_read_mark or dispatch.message_read_mark: a JSON
-- object of the row's id and that time (api's readMarkedNow), set for the rest of that transaction
-- alone. Each trigger takes the time from the setting where its id is the row's, and no later than
-- the row's own time (user_threads_read_mark).
--
-- The two builds. A write that names no such time, as every write of a build before this one
-- does, moves the mark to the row's own time, as before. A build before this one still waits inside
-- its transaction, so that time is still the one before its wait.
--
-- user_threads_record keeps its nine arguments and its behaviour, so the comments trigger is
-- unchanged; it now passes the write's time as the writer's mark to a ten-argument
-- user_threads_record that takes the mark apart from the write's time, which holds the body
-- 20261105093501 wrote. The other participants' rows still take the write's own time.
--
-- `create function` and `create or replace function` write the catalogue alone: they take no lock
-- on user_threads, asks, messages or comments and read or rewrite no row, and each trigger calls
-- its function's new body from its next statement.
create function user_threads_record(
  p_thread uuid, p_kind text, p_author_kind text, p_author_id text, p_at timestamptz,
  p_write uuid, p_reply boolean, p_issue text, p_artifact uuid, p_read_through timestamptz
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
        dismissed_at = null,
        version = version + 1
    where thread_id = p_thread and login is distinct from v_writer;
  end if;
  if v_writer is not null then
    insert into user_threads (login, thread_id, kind, project_key, issue_key, artifact_id, read_through)
    values (v_writer, p_thread, p_kind, v_project, p_issue,
            case when p_issue is null then p_artifact end, p_read_through)
    on conflict (login, thread_id) do update
      set read_through = greatest(user_threads.read_through, excluded.read_through);
  end if;
end;
$$;

create or replace function user_threads_record(
  p_thread uuid, p_kind text, p_author_kind text, p_author_id text, p_at timestamptz,
  p_write uuid, p_reply boolean, p_issue text, p_artifact uuid
) returns void language plpgsql as $$
begin
  perform user_threads_record(
    p_thread, p_kind, p_author_kind, p_author_id, p_at, p_write, p_reply, p_issue, p_artifact, p_at
  );
end;
$$;

-- user_threads_read_mark is the writer's read mark for the row id whose own time is p_at: the time
-- the setting p_setting names for that row, no later than p_at, or p_at where the setting names
-- none or another row. A setting that was never set reads as null, and one set earlier in the
-- session reads as the empty string once its transaction has ended.
create function user_threads_read_mark(p_setting text, p_id uuid, p_at timestamptz)
returns timestamptz language plpgsql stable as $$
declare
  v_mark jsonb := nullif(current_setting(p_setting, true), '')::jsonb;
begin
  if v_mark is not null and (v_mark->>'id')::uuid = p_id then
    return least(p_at, (v_mark->>'at')::timestamptz);
  end if;
  return p_at;
end;
$$;

create or replace function user_threads_ask() returns trigger language plpgsql as $$
declare
  v_at timestamptz;
begin
  if tg_op = 'INSERT' and new.author->>'kind' = 'user' then
    perform user_threads_record(
      new.id, 'ask', 'user', new.author->>'id', new.created_at, null, false,
      new.issue_key, new.artifact_id
    );
  end if;
  if new.answer->>'user' is not null and (tg_op = 'INSERT' or new.answer is distinct from old.answer) then
    v_at := (new.answer->>'at')::timestamptz;
    perform user_threads_record(
      new.id, 'ask', 'user', new.answer->>'user', v_at, new.id, true,
      new.issue_key, new.artifact_id, user_threads_read_mark('dispatch.answer_read_mark', new.id, v_at)
    );
  end if;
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
    select in_reply_to into v_parent from messages where id = v_root;
    v_depth := v_depth + 1;
  end loop;
  perform user_threads_record(
    v_root, 'message', new.author->>'kind', new.author->>'id', new.created_at, new.id, true,
    new.issue_key, null, user_threads_read_mark('dispatch.message_read_mark', new.id, new.created_at)
  );
  return null;
end;
$$;
