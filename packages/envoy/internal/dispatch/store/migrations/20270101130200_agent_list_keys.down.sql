-- Puts back dispatch_session_last_event_keys as 20261229080517 made it, and drops the other two. Run it only once no
-- process serves a build that calls them.
drop function public.dispatch_direct_root_sessions(text, text[]);
drop function public.dispatch_direct_root_keys(text, text[]);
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
