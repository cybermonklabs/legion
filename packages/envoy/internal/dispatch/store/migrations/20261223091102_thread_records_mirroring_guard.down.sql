-- The rollback an operator runs by hand: the thread-record and dismissal-clear functions take back
-- the bodies they had before 20261223091102, which record a reply and clear a dismissal under the
-- mirroring guard too.
create or replace function user_threads_comment() returns trigger language plpgsql as $function$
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

create or replace function user_threads_message() returns trigger language plpgsql as $function$
declare
  v_root uuid := new.id;
  v_parent uuid := new.in_reply_to;
  v_depth integer := 0;
begin
  if new.issue_key is null then
    return null;
  end if;
  while v_parent is not null and v_depth < 64 loop
    v_root := v_parent;
    select in_reply_to into v_parent from messages where id = v_root;
    v_depth := v_depth + 1;
  end loop;
  perform user_threads_record(
    v_root, 'message', new.author->>'kind', new.author->>'id', new.created_at, new.id, true,
    new.issue_key, null
  );
  return null;
end;
$function$;

-- This body holds comment lines of its own. It is sent as a string the do block executes, so a
-- reader that blanks a body's comments (pgmigrate.Statements, which the down-file test applies
-- statements through) leaves it whole and the function comes back byte for byte.
do $restore$
begin
execute $sql$
create or replace function user_agent_thread_dismissed_clear() returns trigger language plpgsql as $function$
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
  delete from user_agent_thread_dismissed where message_id = v_root;
  return null;
end;
$function$
$sql$;
end
$restore$;

create or replace function user_agent_comment_thread_dismissed_clear() returns trigger language plpgsql as $function$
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
