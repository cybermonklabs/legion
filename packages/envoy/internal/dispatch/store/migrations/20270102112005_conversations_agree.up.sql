-- 20270102112005_conversations_agree.up.sql: user_threads takes the dismissed conversations of
-- user_agent_comment_thread_dismissed, and both hold the same from then on.
--
-- The row of a conversation holds the person's dismissal, with the replies that it leaves out (uncovered), and read_through,
-- the time up to which they read the replies. For a copied dismissal that is the time of the first post. The release before
-- this one reads and writes the older table, and keeps each single reply that a person read in user_agent_reply_read. It
-- can run beside this one. So each dismissal and its end go to the other side, and a read_through that moves on puts the
-- replies up to it into user_agent_reply_read, under the agent of the conversation, also a reply that a second agent
-- wrote: the release before deletes what it lists under an agent when the person reads that agent's conversations. A
-- trigger writes only a row that differs, which ends the turn from one side to the other. No trigger fires for a key
-- column alone, because the key fill of the release before can still walk user_threads.
--
-- A reply that is stored with a time at or before read_through moves it back, so the reply is unread. That holds for a
-- comment that the message bridge makes too (dispatch.mirroring), whose dismissal the bridge ends itself.
--
-- A dismissal whose first post is not there stays in the older table alone. No list shows it.
--
-- The copy is compared with the older table before a trigger can write to either, and a difference stops the file.
--
-- Locks: SHARE ROW EXCLUSIVE on both tables, so that no mark comes between the copy and the triggers. The file takes both at
-- once or none, and the runner tries it again. The copied rows take ROW EXCLUSIVE on user_threads.
set local lock_timeout = '500ms';
lock table public.user_agent_comment_thread_dismissed, public.user_threads in share row exclusive mode nowait;

insert into public.user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at, uncovered)
select marked.login, root.id, 'comment', root.direct_session_id, root.created_at, marked.dismissed_at, marked.uncovered
from public.user_agent_comment_thread_dismissed marked
join public.comments root on root.id = marked.comment_id and root.direct_session_id is not null
order by root.id, marked.login
on conflict (login, thread_id) do nothing;

do $$
declare
  v_apart bigint;
begin
  select count(*) into v_apart
  from (
    select marked.login, marked.comment_id, marked.dismissed_at, marked.uncovered from public.user_agent_comment_thread_dismissed marked
    join public.comments root on root.id = marked.comment_id and root.direct_session_id is not null
  ) older
  full join (
    select login, thread_id, dismissed_at, uncovered from public.user_threads where agent_session_id is not null
  ) held on held.login = older.login and held.thread_id = older.comment_id
  where (held.dismissed_at, held.uncovered) is distinct from (older.dismissed_at, older.uncovered);
  if v_apart > 0 then
    raise exception '% dismissed conversations differ between user_agent_comment_thread_dismissed and user_threads', v_apart;
  end if;
end
$$;

create function public.user_threads_of_conversation_dismissal() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
begin
  if tg_op = 'DELETE' then
    update public.user_threads set dismissed_at = null, uncovered = null
    where login = old.login and thread_id = old.comment_id and agent_session_id is not null and dismissed_at is not null;
    return null;
  end if;
  perform from public.user_threads held
  where held.login = new.login and held.thread_id = new.comment_id
    and (held.dismissed_at, held.uncovered) is not distinct from (new.dismissed_at, new.uncovered);
  if found then
    return null;
  end if;
  insert into public.user_threads as held (login, thread_id, kind, agent_session_id, read_through, dismissed_at, uncovered)
  select new.login, root.id, 'comment', root.direct_session_id, root.created_at, new.dismissed_at, new.uncovered
  from public.comments root
  where root.id = new.comment_id and root.direct_session_id is not null
  on conflict (login, thread_id) do update set dismissed_at = excluded.dismissed_at, uncovered = excluded.uncovered
    where held.agent_session_id is not null
      and (held.dismissed_at, held.uncovered) is distinct from (excluded.dismissed_at, excluded.uncovered);
  return null;
end;
$$;
revoke execute on function public.user_threads_of_conversation_dismissal() from public;
create trigger user_threads_of_conversation_dismissal
  after insert or update of dismissed_at, uncovered or delete on public.user_agent_comment_thread_dismissed
  for each row execute function public.user_threads_of_conversation_dismissal();

create function public.user_threads_to_conversation_dismissal() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
begin
  if new.dismissed_at is null then
    delete from public.user_agent_comment_thread_dismissed where comment_id = new.thread_id and login = new.login;
    return null;
  end if;
  insert into public.user_agent_comment_thread_dismissed as held (comment_id, login, dismissed_at, uncovered)
  values (new.thread_id, new.login, new.dismissed_at, new.uncovered)
  on conflict (comment_id, login) do update set dismissed_at = excluded.dismissed_at, uncovered = excluded.uncovered
    where (held.dismissed_at, held.uncovered) is distinct from (excluded.dismissed_at, excluded.uncovered);
  return null;
end;
$$;
revoke execute on function public.user_threads_to_conversation_dismissal() from public;
create trigger user_threads_to_conversation_dismissal
  after insert or update of dismissed_at, uncovered on public.user_threads
  for each row when (new.agent_session_id is not null)
  execute function public.user_threads_to_conversation_dismissal();

create function public.user_threads_to_reply_read() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  v_after timestamptz := case when tg_op = 'UPDATE' then old.read_through else '-infinity' end;
begin
  insert into public.user_agent_reply_read as listed (login, session_id, reply_id)
  select new.login, new.agent_session_id, reply.id
  from public.comments reply
  where reply.reply_to = new.thread_id and reply.author->>'kind' = 'session'
    and reply.created_at > v_after and reply.created_at <= new.read_through
  order by reply.id
  on conflict (login, reply_id) do update set session_id = excluded.session_id
    where listed.session_id <> excluded.session_id;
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
    if not public.dispatch_privacy_active() then
      delete from public.user_agent_comment_thread_dismissed held
      where held.comment_id = v_root
        and not exists (select from public.people p where p.email = held.login and p.member_kind = 'restricted');
    end if;
    update public.user_agent_comment_thread_dismissed set uncovered = array_append(uncovered, new.id) where comment_id = v_root;
  end if;
  update public.user_threads set read_through = new.created_at - interval '1 microsecond'
  where thread_id = v_root and agent_session_id is not null and read_through >= new.created_at;
  return null;
end;
$$;

create function public.control_loses_dismissals() returns trigger language plpgsql as $$
begin
  if tg_table_name = 'user_agent_comment_thread_dismissed' then
    return null;
  end if;
  new.dismissed_at := null;
  return new;
end;
$$;
create trigger a_control_loses_dismissals before insert or update on public.user_agent_comment_thread_dismissed
  for each row when (new.login = 'bela') execute function public.control_loses_dismissals();
create trigger a_control_loses_dismissals before insert or update on public.user_threads
  for each row when (new.login = 'bela') execute function public.control_loses_dismissals();
