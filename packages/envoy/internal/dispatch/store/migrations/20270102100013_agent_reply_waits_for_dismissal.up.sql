-- 20270102100013_agent_reply_waits_for_dismissal.up.sql: a session's reply in a dismissed thread waits for the dismissal.
-- A dismissal locks the root for no key update, so that a stamp can read the root's keys beside it. That lock does not wait
-- for the key share that a reply takes. So the two meet at an advisory lock on the root. The key share
-- stays for a server of the release before, which locks the root for update.
create or replace function user_agent_comment_thread_dismissed_clear() returns trigger language plpgsql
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
  perform pg_advisory_xact_lock_shared(1146309971, hashtext(v_root::text));
  perform 1 from public.comments where id = v_root for key share;
  delete from public.user_agent_comment_thread_dismissed where comment_id = v_root;
  return null;
end;
$$;
