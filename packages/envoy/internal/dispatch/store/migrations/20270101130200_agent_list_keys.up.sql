-- 20270101130200_agent_list_keys.up.sql: three look-ups for the lists of a person's agents.
-- Each runs as the tables' owner and gives only what the caller's policy admits. Nothing here locks a table.
--
-- dispatch_session_last_event_keys leaves out check_in.reminded, as the read of an agent's last activity does: a reminder
-- is no work of the agent that it names.
--
-- dispatch_direct_root_sessions and dispatch_direct_root_keys search comments_direct_roots, whose expressions are not
-- leakproof. The first gives the agents that a person wrote to, of those named or of all. It finds all of them in batches
-- of 64 posts that each start after the last agent of the one before, and so passes over the rest of a long conversation.
-- The second gives the person's first posts to the agents named.
create or replace function public.dispatch_session_last_event_keys(session_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select newest.id
    from (select distinct s.id from unnest(session_ids) s(id)) s
    cross join lateral (
      select t.id
        from public.events t
       where t.actor->>'kind' = 'session' and t.actor->>'id' = s.id
         and t.type <> 'check_in.reminded'
         and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[] or ('*' = any("t"."target_project_keys") and ((select public.dispatch_viewer_open())) and (select public.dispatch_projects_cover_all(((select public.dispatch_viewer_projects()))::text[])))) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open()))))))
         and (not (select public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))
       or t.actor->>'kind' is distinct from 'session'
       or s.id = (select public.dispatch_viewer_session())
       or (array_remove(array[t.actor->>'project', substring(s.id from '^legion-daemon:(.*)$'), substring((t.actor->'act'->>'session') from '^legion-daemon:(.*)$')], null) <@ ((select public.dispatch_viewer_projects()))::text[] or not exists (select from public.projects named where named.key = any(array[t.actor->>'project', substring(s.id from '^legion-daemon:(.*)$'), substring((t.actor->'act'->>'session') from '^legion-daemon:(.*)$')])
           and named.key <> all(((select public.dispatch_viewer_projects()))::text[]) offset 0))
      and (exists (select from public.agent_sessions named where named.id = any(array[s.id, (t.actor->'act'->>'session')])
           and named.project_key is not null and named.project_key <> all(((select public.dispatch_viewer_projects()))::text[]) offset 0)) is not true
      and ((select public.dispatch_viewer_open()) or array[t.actor->>'project', substring(s.id from '^legion-daemon:(.*)$'), substring((t.actor->'act'->>'session') from '^legion-daemon:(.*)$')] && ((select public.dispatch_viewer_projects()))::text[]
           or exists (select from public.agent_sessions placed where placed.id = any(array[s.id, (t.actor->'act'->>'session')])
             and placed.project_key = any(((select public.dispatch_viewer_projects()))::text[]) offset 0)
           or lower(btrim(t.actor->>'owner', E' \t\n\x0b\f\r')) = (select public.dispatch_viewer_person())))
       order by t.created_at desc
       limit 1
    ) newest
$$;
revoke all on function public.dispatch_session_last_event_keys(text[]) from public;
grant execute on function public.dispatch_session_last_event_keys(text[]) to dispatch_app;
create function public.dispatch_direct_root_sessions(login text, session_ids text[]) returns table (direct_session_id text)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  with recursive step as (
    select (select array_agg(distinct batch.id order by batch.id) from (
        select t.direct_session_id as id
          from public.comments t
         where t.direct_session_id is not null and t.reply_to is null
           and t.author->>'kind' = 'user' and lower(t.author->>'id') = login
           and (not (select public.dispatch_request_role()) or ((("t"."project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."project_key" is null and ((select public.dispatch_viewer_open()))))))
           and session_ids is null
         order by t.direct_session_id
         limit 64) batch) as agents
    union all
    select (select array_agg(distinct batch.id order by batch.id) from (
        select t.direct_session_id as id
          from public.comments t
         where t.direct_session_id is not null and t.reply_to is null
           and t.author->>'kind' = 'user' and lower(t.author->>'id') = login
           and (not (select public.dispatch_request_role()) or ((("t"."project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."project_key" is null and ((select public.dispatch_viewer_open()))))))
           and t.direct_session_id > step.agents[cardinality(step.agents)]
         order by t.direct_session_id
         limit 64) batch)
      from step where step.agents is not null
  )
  select unnest(step.agents) from step
  union all
  select named.id
    from (select distinct s.id from unnest(session_ids) s(id)) named
   where exists (
        select from public.comments t
         where t.direct_session_id is not null and t.reply_to is null
           and t.author->>'kind' = 'user' and lower(t.author->>'id') = login
           and (not (select public.dispatch_request_role()) or ((("t"."project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."project_key" is null and ((select public.dispatch_viewer_open()))))))
           and t.direct_session_id = named.id
        offset 0)
$$;
revoke all on function public.dispatch_direct_root_sessions(text, text[]) from public;
grant execute on function public.dispatch_direct_root_sessions(text, text[]) to dispatch_app;
create function public.dispatch_direct_root_keys(login text, session_ids text[]) returns table (id uuid)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.comments t
   where t.direct_session_id is not null and t.reply_to is null
           and t.author->>'kind' = 'user' and lower(t.author->>'id') = login
           and (not (select public.dispatch_request_role()) or ((("t"."project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."project_key" is null and ((select public.dispatch_viewer_open()))))))
           and t.direct_session_id = any(session_ids)
$$;
revoke all on function public.dispatch_direct_root_keys(text, text[]) from public;
grant execute on function public.dispatch_direct_root_keys(text, text[]) to dispatch_app;
