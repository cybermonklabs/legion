-- 20270102091505_conversations_keep_mute.up.sql: a muted conversation with an agent stays dismissed and read while its
-- agent replies, for both server builds.
--
-- user_agent_comment_thread_dismissed_clear runs at each reply of a session in a direct conversation. For a person whose
-- row in user_threads is muted, it now keeps the dismissal in user_agent_comment_thread_dismissed, which the release before
-- reads, and moves read_through up to the reply. The trigger user_threads_to_reply_read_update then puts the reply into
-- user_agent_reply_read, the replies that the release before counts as read. A reply that comes at or before read_through
-- leaves read_through as it is and goes into that list here, so no build counts it unread. For each other person the
-- function does what it did: the reply ends the dismissal and moves read_through back to before the reply.
--
-- No row is muted before the server of this release writes one, so the form before answers each row that exists the same.
-- `create or replace function` takes no lock on any table. The catalog write waits at most 500 ms, and the runner tries the
-- migration again.
set local lock_timeout = '500ms';

create or replace function public.user_agent_comment_thread_dismissed_clear() returns trigger language plpgsql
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
  if pg_catalog.current_setting('dispatch.mirroring', true) is distinct from 'on' then
    delete from public.user_agent_comment_thread_dismissed dismissed
    where dismissed.comment_id = v_root
      and not exists (select from public.user_threads held
                      where held.login = dismissed.login and held.thread_id = v_root and held.muted);
  end if;
  update public.user_threads set read_through = new.created_at - interval '1 microsecond'
  where thread_id = v_root and agent_session_id is not null and not muted and read_through >= new.created_at;
  update public.user_threads set read_through = new.created_at
  where thread_id = v_root and agent_session_id is not null and muted and read_through < new.created_at;
  insert into public.user_agent_reply_read (login, session_id, reply_id)
  select held.login, held.agent_session_id, new.id
  from public.user_threads held
  where held.thread_id = v_root and held.agent_session_id is not null and held.muted
  order by held.login
  on conflict do nothing;
  return null;
end;
$$;
