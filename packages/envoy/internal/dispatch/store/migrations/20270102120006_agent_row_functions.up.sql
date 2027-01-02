-- The agents that a request is not shown, and those of its person, each as one set for a statement. They follow
-- dispatch_session_hidden, and a test compares their answers with its.
--
-- dispatch_agents_hidden is for a full member: each agent that wrote in, reached, belongs to or used a login for a private
-- project that the reader does not see. It answers hashes, so no name leaves it, and nothing to any other reader, from whom
-- each agent of somebody else is hidden alike.
--
-- dispatch_agents_own is for every other reader: the agents of their person, without those that a private project hides
-- from them. While it is unknown in which projects agents wrote, it answers none once a project is private.
--
-- This file locks no table.
create function public.dispatch_agents_hidden() returns setof bigint
language plpgsql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
declare
  unseen text[] := array(
    select p.key from public.projects p
    where p.visibility is distinct from 'public'
      and p.key <> all(coalesce(string_to_array(nullif(current_setting('dispatch.viewer_sees', true), ''), ','), '{}'::text[])));
begin
  if not public.dispatch_viewer_open() then
    return;
  end if;
  return query
    select hashtextextended(placed.session_id, 0) from public.session_projects placed where placed.project_key = any(unseen)
    union all select hashtextextended(reached.session_id, 0) from public.session_reached_projects reached where reached.project_key = any(unseen)
    union all select hashtextextended(used.id, 0) from public.agent_sessions used where used.project_key = any(unseen)
    union all select hashtextextended(used.id, 0) from public.agent_sessions used where used.target_project_keys && unseen;
end
$$;
revoke all on function public.dispatch_agents_hidden() from public;
grant execute on function public.dispatch_agents_hidden() to dispatch_app;
create function public.dispatch_agents_own() returns setof text
language plpgsql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
declare
  unseen text[] := array(
    select p.key from public.projects p
    where p.visibility is distinct from 'public'
      and p.key <> all(coalesce(string_to_array(nullif(current_setting('dispatch.viewer_sees', true), ''), ','), '{}'::text[])));
  me text := public.dispatch_viewer_person();
begin
  if coalesce(public.dispatch_privacy_active(), true) and not exists (select from public.session_projects_filled) then
    return;
  end if;
  return query
    with used as materialized (
      select held.id from public.agent_sessions held where held.person = me
    ), tied as materialized (
      select held.session_id as id, held.first_at from public.session_owners held where held.login = me
    ), own as materialized (
      select used.id from used
      union all
      select tied.id from tied
      where tied.id not in (select used.id from used)
        and not exists (
          select from public.session_owners newer
          where newer.session_id = tied.id and (newer.first_at > tied.first_at or newer.first_at = tied.first_at and newer.login <> me)
          offset 0)
    )
    select own.id from own where own.id not in (
    select placed.session_id from public.session_projects placed where placed.project_key = any(unseen)
    union all select reached.session_id from public.session_reached_projects reached where reached.project_key = any(unseen)
    union all select used.id from public.agent_sessions used where used.project_key = any(unseen)
    union all select used.id from public.agent_sessions used where used.target_project_keys && unseen);
end
$$;
revoke all on function public.dispatch_agents_own() from public;
grant execute on function public.dispatch_agents_own() to dispatch_app;
