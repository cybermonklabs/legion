-- 20261229100004_drop_session_tables.up.sql
--
-- Drops session_projects, session_projects_filled, session_reached_projects and
-- route_roster_session_projects. The release before this one reads none of them: who may read a
-- session's conversation stands in agent_sessions. Only the triggers dropped here still write them, and
-- one that stayed would make the removal of a grant or a change of owner fail.
--
-- It refuses where a kept pair is not in its session's row, and where the roster lists a project for a
-- session, which no build ever stored. It takes projects, project_access and route_roster first, in the
-- order in which their writers do, and their readers wait until the commit.
set local lock_timeout = '500ms';

lock table public.projects, public.project_access, public.route_roster in access exclusive mode;
lock table public.session_projects, public.session_projects_filled, public.session_reached_projects,
    public.route_roster_session_projects in access exclusive mode;

do $$
declare
    missing bigint;
begin
    select count(*) into missing
    from public.session_reached_projects pair
    left join public.agent_sessions held on held.id = pair.session_id
    where octet_length(pair.session_id) <= 1024
        and pair.first_at < (select applied_at from public.schema_migrations where version = 20261225202759)
        and (held.target_project_keys @> array[pair.project_key]) is not true;
    if missing > 0 then
        raise exception 'agent_sessions lacks % projects that session_reached_projects holds, so no session table was dropped', missing
            using errcode = 'object_not_in_prerequisite_state',
                hint = 'Add each project to target_project_keys of its session, then start this release again.';
    end if;
    if exists (
        select from public.route_roster_session_projects listener
        cross join lateral jsonb_each(listener.projects) held (session, projects)
        where jsonb_typeof(held.projects) = 'array' and held.projects <> '[]'
    ) then
        raise exception 'route_roster_session_projects lists a project for a session, so no session table was dropped'
            using errcode = 'object_not_in_prerequisite_state',
                hint = 'Decide what becomes of these projects, then start this release again.';
    end if;
end
$$;

drop trigger projects_made_private_reached on public.projects;
drop trigger projects_session_projects_swept on public.projects;
drop trigger projects_owner_changed_reached on public.projects;
drop trigger project_access_grant_removed_reached on public.project_access;
drop trigger route_roster_session_projects_sync on public.route_roster;
drop function public.record_project_made_private();
drop function public.projects_session_projects_swept();
drop function public.record_project_owner_changed();
drop function public.record_project_grant_removed();
drop function public.sync_route_roster_session_projects();
drop table public.session_projects, public.session_projects_filled, public.session_reached_projects,
    public.route_roster_session_projects;
