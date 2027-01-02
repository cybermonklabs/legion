-- B: the columns, in a transaction of their own
begin;
set local lock_timeout = '500ms';
alter table public.user_threads
  add column agent_session_id text,
  alter column project_key drop not null,
  add constraint user_threads_project_or_agent check (num_nonnulls(project_key, agent_session_id) = 1);
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (agent_session_id) on public.user_threads to dispatch_reader;
  end if;
end
$$;
commit;

-- C: marked non-transactional
create index concurrently if not exists user_threads_conversations on public.user_threads
  (login, dismissed_at desc, thread_id desc) include (read_through, agent_session_id) where agent_session_id is not null;

-- D: the triggers, then the copy
begin;
set local lock_timeout = '500ms';
lock table public.user_agent_comment_thread_dismissed, public.user_threads in share row exclusive mode nowait;

create function public.user_threads_of_conversation_dismissal() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
begin
  if tg_op = 'DELETE' then
    update public.user_threads set dismissed_at = null
    where login = old.login and thread_id = old.comment_id and agent_session_id is not null and dismissed_at is not null;
    return null;
  end if;
  perform from public.user_threads held
  where held.login = new.login and held.thread_id = new.comment_id and held.dismissed_at = new.dismissed_at;
  if found then
    return null;
  end if;
  insert into public.user_threads as held (login, thread_id, kind, agent_session_id, read_through, dismissed_at)
  select new.login, root.id, 'comment', root.direct_session_id, root.created_at, new.dismissed_at
  from public.comments root
  where root.id = new.comment_id and root.direct_session_id is not null
  on conflict (login, thread_id) do update set dismissed_at = excluded.dismissed_at
    where held.agent_session_id is not null and held.dismissed_at is distinct from excluded.dismissed_at;
  return null;
end;
$$;
revoke execute on function public.user_threads_of_conversation_dismissal() from public;
create trigger user_threads_of_conversation_dismissal
  after insert or update of dismissed_at or delete on public.user_agent_comment_thread_dismissed
  for each row execute function public.user_threads_of_conversation_dismissal();

create function public.user_threads_to_conversation_dismissal() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
begin
  if new.dismissed_at is null then
    delete from public.user_agent_comment_thread_dismissed where comment_id = new.thread_id and login = new.login;
    return null;
  end if;
  insert into public.user_agent_comment_thread_dismissed as held (comment_id, login, dismissed_at)
  values (new.thread_id, new.login, new.dismissed_at)
  on conflict (comment_id, login) do update set dismissed_at = excluded.dismissed_at
    where held.dismissed_at is distinct from excluded.dismissed_at;
  return null;
end;
$$;
revoke execute on function public.user_threads_to_conversation_dismissal() from public;
create trigger user_threads_to_conversation_dismissal
  after insert or update of dismissed_at on public.user_threads
  for each row when (new.agent_session_id is not null)
  execute function public.user_threads_to_conversation_dismissal();

create function public.user_threads_to_reply_read() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  v_after timestamptz := case when tg_op = 'UPDATE' then old.read_through else '-infinity' end;
begin
  insert into public.user_agent_reply_read (login, session_id, reply_id)
  select new.login, new.agent_session_id, reply.id
  from public.comments reply
  where reply.reply_to = new.thread_id and reply.author->>'kind' = 'session'
    and reply.created_at > v_after and reply.created_at <= new.read_through
  order by reply.id
  on conflict do nothing;
  return null;
end;
$$;
revoke execute on function public.user_threads_to_reply_read() from public;
create trigger user_threads_to_reply_read_insert after insert on public.user_threads
  for each row when (new.agent_session_id is not null) execute function public.user_threads_to_reply_read();
create trigger user_threads_to_reply_read_update after update of read_through on public.user_threads
  for each row when (new.agent_session_id is not null and new.read_through > old.read_through)
  execute function public.user_threads_to_reply_read();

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
    delete from public.user_agent_comment_thread_dismissed where comment_id = v_root;
  end if;
  update public.user_threads set read_through = new.created_at - interval '1 microsecond'
  where thread_id = v_root and agent_session_id is not null and read_through >= new.created_at;
  return null;
end;
$$;

insert into public.user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at)
select marked.login, root.id, 'comment', root.direct_session_id, root.created_at, marked.dismissed_at
from public.user_agent_comment_thread_dismissed marked
join public.comments root on root.id = marked.comment_id and root.direct_session_id is not null
order by root.id, marked.login
on conflict (login, thread_id) do nothing;
commit;
