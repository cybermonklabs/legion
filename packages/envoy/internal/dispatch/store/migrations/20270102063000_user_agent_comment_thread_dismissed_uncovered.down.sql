-- Puts back the function that deletes a dismissal at each answer of an agent, as 20261230200022 made
-- it. It deletes the dismissals that leave an answer out, so their conversations show in the Inbox
-- again, and drops the column, and the index on it with it. Run it only once no process serves a build
-- that reads the column.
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
  delete from public.user_agent_comment_thread_dismissed where comment_id = v_root;
  return null;
end;
$$;

delete from public.user_agent_comment_thread_dismissed where uncovered is not null;
alter table public.user_agent_comment_thread_dismissed drop column uncovered;
delete from public.schema_migrations where version in (20270102063000, 20270102063001);
