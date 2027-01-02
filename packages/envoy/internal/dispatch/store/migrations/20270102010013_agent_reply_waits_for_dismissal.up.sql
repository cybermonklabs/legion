-- 20270102010013_agent_reply_waits_for_dismissal.up.sql: a session's reply in a dismissed thread waits for the dismissal.
-- A dismissal locks the root for no key update, so that a stamp can read the root's keys beside it. That lock does not wait
-- for the key share that a reply takes. So the two meet at an advisory lock on the root. The key share
-- stays for a server of the release before, which locks the root for update.
create or replace function public.user_agent_thread_dismissed_clear() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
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
  perform pg_advisory_xact_lock_shared(1146309971, hashtext(v_root::text));
  perform 1 from messages where id = v_root for key share;
  delete from user_agent_thread_dismissed where message_id = v_root;
  return null;
end;
$$;
