-- Keep muted Reply threads dismissed and read while either server build writes replies.
-- The constant default adds no table rewrite. A restore by either build clears dismissed_at, and
-- with it muted. The lock waits at most 500 ms, and the runner tries the migration again.
set local lock_timeout = '500ms';

alter table user_threads add column muted boolean not null default false;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (muted) on public.user_threads to dispatch_reader;
  end if;
end
$$;

create function user_threads_keep_mute() returns trigger language plpgsql as $$
begin
  if new.dismissed_at is null then
    new.muted := false;
  elsif old.muted then
    new.dismissed_at := old.dismissed_at;
  end if;
  return new;
end;
$$;

create trigger user_threads_keep_mute before update of dismissed_at, muted on user_threads
  for each row when (old.muted or new.muted)
  execute function user_threads_keep_mute();

-- A row of user_threads without read_through is a person's snooze of a question and nothing more: it gives the person
-- no part in the thread, so a reply is no news to them, and the reply leaves that row as it is. A write of the person's
-- own still gives it a read_through, and the replies after that write mark it unread. A reply leaves a muted row
-- dismissed and marks it read through the reply.
create or replace function public.user_threads_record(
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
    where thread_id = p_thread and login is distinct from v_writer and read_through is not null;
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
