-- The rollback an operator runs by hand: the thread-record and dismissal-clear functions of
-- comments take back the bodies they had before 20261230200022, which record a reply and clear a
-- dismissal under the mirroring guard too.
create or replace function user_threads_comment() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $function$
begin
  perform user_threads_record(
    coalesce(new.ask_id, new.reply_to, new.id),
    case when new.ask_id is not null then 'ask' else 'comment' end,
    new.author->>'kind', new.author->>'id', new.created_at, new.id, true,
    new.issue_key, new.artifact_id
  );
  return null;
end;
$function$;

create or replace function user_agent_comment_thread_dismissed_clear() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $function$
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
  delete from public.user_agent_comment_thread_dismissed where comment_id = v_root;
  return null;
end;
$function$;
delete from public.schema_migrations where version = 20261230200022;
