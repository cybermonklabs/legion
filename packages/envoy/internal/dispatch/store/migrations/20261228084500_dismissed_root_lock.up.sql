-- A session's reply waits for a running dismissal of its thread by an advisory lock on the root. A dismissal cannot hold the
-- root's row against key shares: an issue create that cites the root takes one in its row-security stamp while it holds the
-- project's lock, which the dismissal takes last. The trigger's own key share stays for what takes the row alone: a person's
-- own reply, and a dismissal of an earlier release.
set local lock_timeout = '500ms';
create or replace function public.user_agent_thread_dismissed_clear() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  v_root uuid := new.id;
  v_parent uuid := new.in_reply_to;
  v_depth integer := 0;
begin
  -- A root is dismissed by the person who sent it; a root's own insert can clear nothing, and a
  -- write by anyone but the session leaves the mark where it is.
  if new.in_reply_to is null or new.author->>'kind' <> 'session' then
    return null;
  end if;
  while v_parent is not null and v_depth < 64 loop
    v_root := v_parent;
    select in_reply_to into v_parent from messages where id = v_root;
    v_depth := v_depth + 1;
  end loop;
  perform 1 from messages where id = v_root for key share;
  perform pg_advisory_xact_lock_shared(1146309971, hashtext(v_root::text));
  delete from user_agent_thread_dismissed where message_id = v_root;
  return null;
end;
$$;
