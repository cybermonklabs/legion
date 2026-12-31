-- The stored values of agents (agent_activity, agent_roster, user_agent_unread) and the mark of a muted thread stop.
--
-- The release that brought them is reverted. Its migrations stay, since a version that landed is never taken out, so
-- its triggers still run for each write of events, asks, issues, messages, route_roster and the marks of a person.
-- From here on their functions do nothing, and six functions of the release before it have that release's text again.
--
-- It replaces functions alone, so it takes no lock on a table, and it can run again with no effect.
-- Until a server of the reverted release ends, its GET /api/v2/agents answers 503, since the stored roster grows older
-- than the one that it fetches. Its other reads answer with values that no longer move.
-- The tables keep their last values, and no server of this release reads them.
-- To bring the values back, a later migration gives the functions their text, empties the tables and starts the fills.
create or replace function public.agent_activity_asks_owed() returns trigger language plpgsql
  security invoker set search_path = pg_catalog, public, pg_temp as $$ begin return null; end; $$;
create or replace function public.agent_activity_asks_truncated() returns trigger language plpgsql
  security invoker set search_path = pg_catalog, public, pg_temp as $$ begin return null; end; $$;
create or replace function public.agent_activity_events_owed() returns trigger language plpgsql
  security invoker set search_path = pg_catalog, public, pg_temp as $$ begin return null; end; $$;
create or replace function public.agent_activity_events_truncated() returns trigger language plpgsql
  security invoker set search_path = pg_catalog, public, pg_temp as $$ begin return null; end; $$;
create or replace function public.agent_activity_issue_closed_owed() returns trigger language plpgsql
  security invoker set search_path = pg_catalog, public, pg_temp as $$ begin return null; end; $$;
create or replace function public.agent_roster_cleared() returns trigger language plpgsql
  security invoker set search_path = pg_catalog, public, pg_temp as $$ begin return null; end; $$;
create or replace function public.agent_roster_kept() returns trigger language plpgsql
  security invoker set search_path = pg_catalog, public, pg_temp as $$ begin return null; end; $$;
create or replace function public.kept_values_settle() returns trigger language plpgsql
  security invoker set search_path = pg_catalog, public, pg_temp as $$ begin return null; end; $$;
create or replace function public.user_agent_unread_messages_owed() returns trigger language plpgsql
  security invoker set search_path = pg_catalog, public, pg_temp as $$ begin return null; end; $$;
create or replace function public.user_agent_unread_messages_truncated() returns trigger language plpgsql
  security invoker set search_path = pg_catalog, public, pg_temp as $$ begin return null; end; $$;
create or replace function public.user_agent_unread_read_owed() returns trigger language plpgsql
  security invoker set search_path = pg_catalog, public, pg_temp as $$ begin return null; end; $$;
create or replace function public.user_agent_unread_refresh_every_pair() returns trigger language plpgsql
  security invoker set search_path = pg_catalog, public, pg_temp as $$ begin return null; end; $$;
create or replace function public.user_agent_unread_reply_read_owed() returns trigger language plpgsql
  security invoker set search_path = pg_catalog, public, pg_temp as $$ begin return null; end; $$;
create or replace function public.user_agent_unread_state_owed() returns trigger language plpgsql
  security invoker set search_path = pg_catalog, public, pg_temp as $$ begin return null; end; $$;
create or replace function public.user_threads_keep_mute() returns trigger language plpgsql
  security invoker set search_path = pg_catalog, public, pg_temp as $$ begin return new; end; $$;
CREATE OR REPLACE FUNCTION public.events_issue_last_event_delete()
 RETURNS trigger
 LANGUAGE plpgsql
AS $function$
begin
  with remaining as (
    select d.issue_key as key,
      -- The group by turns off the planner's min/max rewrite (order by id desc limit 1), whose
      -- backward scan of the primary key would pass every newer event of other issues.
      (select max(e.id) from events e where e.issue_key = d.issue_key group by e.issue_key) as max_id
    from (
      select distinct issue_key
      from removed
      where issue_key is not null
    ) d
  ), emptied as (
    delete from issue_last_event l
    using remaining r
    where l.key = r.key
      and r.max_id is null
  )
  insert into issue_last_event as l (key, project_key, last_event_id)
  select i.key, i.project_key, r.max_id
  from remaining r
  join issues i on i.key = r.key
  where r.max_id is not null
  on conflict (key) do update set last_event_id = excluded.last_event_id
    where l.last_event_id <> excluded.last_event_id;
  return null;
end;
$function$;
CREATE OR REPLACE FUNCTION public.events_issue_last_event_insert()
 RETURNS trigger
 LANGUAGE plpgsql
 SET enable_seqscan TO 'off'
AS $function$
begin
  with inserted as materialized (
    select a.issue_key, max(a.id) as id
    from appended a
    where a.issue_key is not null
    group by a.issue_key
  ), rowless as materialized (
    select n.issue_key, n.id
    from inserted n
    where not exists (select 1 from issue_last_event s where s.key = n.issue_key)
  ), later as materialized (
    select e.issue_key, max(e.id) as id
    from (
      -- offset 0 keeps the filter on the issue out of this scan, so it can use the primary key
      -- alone: through the index on (issue_key, seq) it would read every event of the issue.
      select e.issue_key, e.id
      from events e
      where exists (select 1 from rowless)
        and e.id > (select min(r.id) from rowless r)
      order by e.id desc
      offset 0
    ) e
    where e.issue_key in (select r.issue_key from rowless r)
    group by e.issue_key
  )
  insert into issue_last_event as l (key, project_key, last_event_id)
  select i.key, i.project_key, greatest(n.id, later.id)
  from inserted n
  join issues i on i.key = n.issue_key
  left join issue_last_event s on s.key = n.issue_key
  left join later on later.issue_key = n.issue_key
  where s.key is null or n.id > s.last_event_id
  on conflict (key) do update set last_event_id = excluded.last_event_id
    where l.last_event_id < excluded.last_event_id;
  return null;
end;
$function$;
CREATE OR REPLACE FUNCTION public.events_issue_last_event_truncate()
 RETURNS trigger
 LANGUAGE plpgsql
AS $function$
begin
  delete from issue_last_event;
  return null;
end;
$function$;
CREATE OR REPLACE FUNCTION public.user_agent_thread_dismissed_clear()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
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
$function$;
CREATE OR REPLACE FUNCTION public.user_threads_message()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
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
CREATE OR REPLACE FUNCTION public.user_threads_record(p_thread uuid, p_kind text, p_author_kind text, p_author_id text, p_at timestamp with time zone, p_write uuid, p_reply boolean, p_issue text, p_artifact uuid)
 RETURNS void
 LANGUAGE plpgsql
AS $function$
declare
  v_writer text := case when p_author_kind = 'user' then user_threads_login(p_author_id) end;
  v_project text;
begin
  if p_issue is not null then
    select project_key into v_project from issues where key = p_issue;
  elsif p_artifact is not null then
    select project_key into v_project from artifacts where id = p_artifact;
  end if;
  if v_project is null then
    return;
  end if;
  if p_reply then
    update user_threads
    set replied_at = greatest(replied_at, p_at),
        last_reply_id = case when replied_at is null or p_at >= replied_at then p_write else last_reply_id end,
        dismissed_at = null,
        version = version + 1
    where thread_id = p_thread and login is distinct from v_writer;
  end if;
  if v_writer is not null then
    insert into user_threads (login, thread_id, kind, project_key, issue_key, artifact_id, read_through)
    values (v_writer, p_thread, p_kind, v_project, p_issue,
            case when p_issue is null then p_artifact end, p_at)
    on conflict (login, thread_id) do update
      set read_through = greatest(user_threads.read_through, excluded.read_through);
  end if;
end;
$function$;
