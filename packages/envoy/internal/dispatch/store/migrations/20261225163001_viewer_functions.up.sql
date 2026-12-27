-- A project counts as private from the start of its preparation, so no request that skips its hidden-row
-- checks starts after that. A project's newest preparation alone decides: a cancelled one ends its older ones.
-- It runs as its owner: a policy on projects would hide from dispatch_app the private project it looks for.
create function public.dispatch_privacy_active() returns boolean
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select exists (select from public.projects where visibility = 'private')
    or exists (
      select from (
        select distinct on (project_key) state
        from public.project_privacy_preparations
        order by project_key, revision desc
      ) newest
      where newest.state in ('preparing', 'committed'))
$$;

revoke execute on function public.dispatch_privacy_active() from public;
grant execute on function public.dispatch_privacy_active() to dispatch_app;

-- Missing transaction-local viewer settings admit no project or unscoped row.
-- The server skips its hidden-row checks for an open viewer while privacy is not active, so that viewer's
-- projects are then every project of the statement's snapshot, one made after its grants were read included.
-- The anti-join reads each of the two lists once, where <> all compares each project with each installed key.
create function public.dispatch_viewer_projects() returns text[]
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select case
    when current_setting('dispatch.viewer_open', true) = 'true'
      and not public.dispatch_privacy_active()
      then installed.keys || array(
        select p.key from public.projects p
        where not exists (select from unnest(installed.keys) installed_key where installed_key = p.key))
    else installed.keys
  end
  from (select coalesce(string_to_array(nullif(current_setting('dispatch.viewer_sees', true), ''), ','), '{}'::text[]) as keys) installed
$$;

revoke execute on function public.dispatch_viewer_projects() from public;
grant execute on function public.dispatch_viewer_projects() to dispatch_app;

create function public.dispatch_viewer_open() returns boolean
language sql stable parallel safe
as $$ select coalesce(current_setting('dispatch.viewer_open', true) = 'true', false) $$;

create function public.dispatch_viewer_person() returns text
language sql stable parallel safe
as $$ select nullif(current_setting('dispatch.viewer_person', true), '') $$;

create function public.dispatch_viewer_session() returns text
language sql stable parallel safe
as $$ select nullif(current_setting('dispatch.viewer_session', true), '') $$;

create function public.dispatch_viewer_project() returns text
language sql stable parallel safe
as $$ select nullif(current_setting('dispatch.viewer_project', true), '') $$;

create function public.dispatch_viewer_parties() returns text[]
language sql stable parallel safe
as $$ select array_remove(array['person:' || public.dispatch_viewer_person()], null) $$;

create function public.dispatch_request_role() returns boolean
language sql stable parallel safe
as $$ select 'dispatch_app' in (current_user, session_user, current_setting('role', true)) $$;
