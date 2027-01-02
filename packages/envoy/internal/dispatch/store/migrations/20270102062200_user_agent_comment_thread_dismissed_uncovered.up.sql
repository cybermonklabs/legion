-- The answers that a person's dismissal of a conversation with an agent does not cover.
--
-- A dismissal covers the answers that the one who dismisses may read. uncovered is null where that is
-- every answer. Else it holds the ids of the others, and is never empty: the dismissal stands for a
-- reader who may read none of them.
--
-- A dismissal writes the list from the unread answers. The trigger below adds an agent's answer to it,
-- because it cannot tell who reads the answer. While no project is private, everybody but a limited
-- member reads each answer, so the trigger deletes their dismissals then, as before. It compares no
-- times, because an answer has the time at which its transaction began, which can be before a dismissal
-- that was saved first.
--
-- The release before does not read the column. No dismissal has a list until a project is private or a
-- limited member dismisses a conversation, so that release works until then as it did.
set local lock_timeout = '500ms';
alter table public.user_agent_comment_thread_dismissed add column uncovered uuid[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (uncovered) on public.user_agent_comment_thread_dismissed to dispatch_reader;
  end if;
end
$$;

create or replace function public.user_agent_comment_thread_dismissed_clear() returns trigger language plpgsql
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
  if not public.dispatch_privacy_active() then
    delete from public.user_agent_comment_thread_dismissed held
    where held.comment_id = v_root
      and not exists (select from public.people p where p.email = held.login and p.member_kind = 'restricted');
  end if;
  update public.user_agent_comment_thread_dismissed set uncovered = array_append(uncovered, new.id) where comment_id = v_root;
  return null;
end;
$$;
