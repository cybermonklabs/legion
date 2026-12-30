-- A direct Agent reply keeps its author's muted dismissal and records the reply as read.
-- The constant default adds no table rewrite. Restoring in either build deletes the mark.
alter table user_agent_thread_dismissed add column muted boolean not null default false;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (muted) on public.user_agent_thread_dismissed to dispatch_reader;
  end if;
end
$$;

create or replace function user_agent_thread_dismissed_clear() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  v_root uuid;
  v_target text;
begin
  if new.issue_key is not null or new.in_reply_to is null or new.author->>'kind' <> 'session' then
    return null;
  end if;
  v_root := inbox_message_root(new.in_reply_to);
  select target into v_target from messages where id = v_root for key share;
  -- The root lock orders this reply with Mute. The dismissal row lock orders it with legacy restore.
  insert into user_agent_reply_read (login, session_id, reply_id)
  select d.login, substr(v_target, length('session:') + 1), new.id
  from user_agent_thread_dismissed d
  where d.message_id = v_root and d.muted
  order by d.login
  for no key update of d
  on conflict do nothing;
  delete from user_agent_thread_dismissed where message_id = v_root and not muted;
  return null;
end;
$$;
revoke execute on function user_agent_thread_dismissed_clear() from public;
