-- 20270102130500_subscription_event_keys.up.sql: the function that finds for a request what was asked of an agent's
-- subscriptions and what its program reported, by the agent that the event's payload names (events_subscription_session).
-- A policy keeps a request's condition on the payload out of that index, because ->> is not leakproof. The function
-- searches the index as the owner and gives only the ids of the events that the caller's policy admits, as those of
-- 20261229080517_event_keys do. It locks no table and writes no row.
create function public.dispatch_subscription_event_keys(session_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select t.id
    from public.events t
   where t.type in ('subscription.remove_requested', 'subscription.removed')
     and t.payload->>'session_id' = any(session_ids)
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[] or ('*' = any("t"."target_project_keys") and ((select public.dispatch_viewer_open())) and (select public.dispatch_projects_cover_all(((select public.dispatch_viewer_projects()))::text[])))) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open()))))))
$$;
revoke all on function public.dispatch_subscription_event_keys(text[]) from public;
grant execute on function public.dispatch_subscription_event_keys(text[]) to dispatch_app;
