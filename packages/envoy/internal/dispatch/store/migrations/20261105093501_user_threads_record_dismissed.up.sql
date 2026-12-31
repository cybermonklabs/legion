-- replaces: 20261105093501_user_threads_record_dismissed.up.sql sha256:fe361b795cd197510cfbed38efdec8b969a4547e7022d829a92aa26396bb7bd9
-- replaces: 20261105093501_user_threads_record_dismissed.up.sql sha256:937db1f169749956b0fceffdd344e3da34e3be11d634b7a1e1352e9e84f18cd4
-- replaces: 20261105093501_user_threads_record_dismissed.up.sql sha256:3874e0b78e822c096e027814eb7f8ca71a0db1a857883db10d83643ca9257678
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
        dismissed_at = null,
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
