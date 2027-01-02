-- Null marks ordinary thread participation. True marks enrollment by a daemon's private
-- assignee notification. A public reply or mention makes it false. Keep false distinct from
-- null so a later receipt replay can use the event's audience at the time of that write.
-- The nullable column and function replacement change only the catalog. The column takes
-- ACCESS EXCLUSIVE on user_threads for the catalog write, with no table scan or rewrite.
-- Roll every Dispatch writer that projects a thread audience before enabling private enrollment.
set local lock_timeout = '500ms';

alter table user_threads add column assignee_enrollment_private boolean;

-- The function is the form of 20270101054037 (a row without read_through gets no reply marks), and a write of the
-- person's own makes a private enrollment public.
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
        dismissed_at = null,
        version = version + 1
    where thread_id = p_thread and login is distinct from v_writer and read_through is not null;
  end if;
  if v_writer is not null then
    insert into user_threads (login, thread_id, kind, project_key, issue_key, artifact_id, read_through)
    values (v_writer, p_thread, p_kind, v_project, p_issue,
            case when p_issue is null then p_artifact end, p_at)
    on conflict (login, thread_id) do update
      set read_through = greatest(user_threads.read_through, excluded.read_through),
          assignee_enrollment_private = case when user_threads.assignee_enrollment_private is not null then false end;
  end if;
end;
$$;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (assignee_enrollment_private) on public.user_threads to dispatch_reader;
  end if;
end
$$;
