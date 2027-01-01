-- Session identity uses its immutable initial project; a transcript also counts each project that a credential used with
-- the session was held to.
-- agent_sessions.person is no proof that nobody else used the session, so a session of no project is a limited member's
-- own only where dispatch_session_reader_person says so. The person is compared first, so that a list of many sessions
-- reads the history only for those of the caller. A session that the caller's credential proves sees its own identity
-- whatever the history says; its transcript can hold another person's words, so that proof does not open it.
-- A transcript counts a project's name only while the project exists, so deleting a project would open what it had closed.
-- A metadata change announces access before commit, while an unchanged heartbeat sends no notification.
set local lock_timeout = '3s';

-- Each function takes its reader from the settings of the transaction, as the policies do, and none from its caller.
-- The reader's own list comes first: it costs more to ask whether anything is private, and a list of agents asks once for
-- each session.
create function public.dispatch_viewer_sees(project text) returns boolean
language sql stable parallel safe
as $$
  select coalesce(project = any(string_to_array(nullif(current_setting('dispatch.viewer_sees', true), ''), ',')), false)
    or project is not null and public.dispatch_viewer_open() and not public.dispatch_privacy_active()
$$;

-- A row alone is no record that a session used Dispatch: 20261229080511 and 20261229080512 give one to each session in the
-- listener's list. Such a row holds no person, no project and no list, and is marked seen_before, and a use leaves one of
-- these in it or makes a row without the mark. Only a credential that lost its whole list leaves none, where it is of no person or of another than the row names. The key fill makes rows that look like the migrations' for the sessions
-- that stored entries name. So where the row says nothing, an entry of the session or a person tied to it decides.
create function public.dispatch_session_recorded(session_id text) returns boolean
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp
begin atomic
select exists (
        select from public.agent_sessions held
        where held.id = $1 and (
            held.person is not null or held.project_key is not null or held.target_project_keys <> '{}'
            or held.used_without_list_by is not null or not held.seen_before
            or exists (select from public.events e where e.actor ->> 'kind' = 'session' and e.actor ->> 'id' = $1)
            or exists (select from public.events e where e.actor -> 'act' ->> 'session' = $1))
    ) or exists (select from public.session_owners tied where tied.session_id = $1);
end;
revoke all on function public.dispatch_session_recorded(text) from public;
grant execute on function public.dispatch_session_recorded(text) to dispatch_app;

create function public.dispatch_session_visible(session_id text) returns boolean
language sql stable security definer cost 0.0001 set search_path = pg_catalog, public, pg_temp
begin atomic
select coalesce((
        select case when held.project_key is null then
            public.dispatch_viewer_open() or held.id = public.dispatch_viewer_session()
            or held.person = public.dispatch_viewer_person() and public.dispatch_session_reader_person(held.person, held.first_at, held.seen_before) is not null
        else public.dispatch_viewer_sees(held.project_key) end
        from public.agent_sessions held where held.id = $1
    ), public.dispatch_viewer_open());
end;
revoke all on function public.dispatch_session_visible(text) from public;
grant execute on function public.dispatch_session_visible(text) to dispatch_app;

create function public.dispatch_session_content_visible(session_id text) returns boolean
language sql stable security definer cost 0.0001 set search_path = pg_catalog, public, pg_temp
begin atomic
select coalesce((
        select (public.dispatch_viewer_open() and (public.dispatch_session_recorded(held.id) or not public.dispatch_privacy_active())
                or held.person = public.dispatch_viewer_person() and public.dispatch_session_reader_person(held.person, held.first_at, held.seen_before) is not null)
            and (held.project_key is null or public.dispatch_viewer_sees(held.project_key))
            and not exists (
                select from unnest(held.target_project_keys) project(key)
                where not public.dispatch_viewer_sees(project.key)
                    and exists (select from public.projects known where known.key = project.key offset 0))
        from public.agent_sessions held where held.id = $1
    ), false);
end;
revoke all on function public.dispatch_session_content_visible(text) from public;
grant execute on function public.dispatch_session_content_visible(text) to dispatch_app;

-- The servers of earlier builds record a session's projects in session_projects and session_reached_projects, and ask
-- these two functions, so both keep the bodies that read those tables: agent_sessions holds no project for such a
-- session, and the functions above would show it to everybody. They run as the tables' owner, since dispatch_app may
-- not read those tables, and a request of the release before runs as dispatch_app once row security is on or somebody is
-- limited.
alter function public.session_clause_visible(text, jsonb, boolean) security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.session_clause_visible(text, jsonb, boolean) from public;
grant execute on function public.session_clause_visible(text, jsonb, boolean) to dispatch_app;
alter function public.session_content_visible(text, jsonb) security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.session_content_visible(text, jsonb) from public;
grant execute on function public.session_content_visible(text, jsonb) to dispatch_app;

-- The search coverage counts how many listed sessions the caller sees, a fact that row security hides. The number names no
-- session.
-- "offset 0" keeps the viewer a row of its own: PostgreSQL would otherwise ask for it again for each listed session.
create function public.dispatch_search_coverage_facts()
returns table (sessions bigint)
language sql stable security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select (select count(*)
       from public.route_roster r cross join lateral jsonb_array_elements(r.sessions) listed
      where (viewer.open and not viewer.private)
         or public.dispatch_session_visible(listed.value ->> 'session_id'))
    from (select public.dispatch_viewer_open() as open, public.dispatch_privacy_active() as private offset 0) viewer
$$;
revoke all on function public.dispatch_search_coverage_facts() from public;
grant execute on function public.dispatch_search_coverage_facts() to dispatch_app;

create function public.session_title_readable(session_id text) returns table(present boolean, title text)
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp
as $$
    select true, case when public.dispatch_viewer_sees(held.project_key)
        or held.project_key is null and (public.dispatch_viewer_open() or held.owner is not null and held.parties && public.dispatch_viewer_parties())
        then held.title end
    from public.session_titles held where held.session_id = $1
$$;
revoke all on function public.session_title_readable(text) from public;
grant execute on function public.session_title_readable(text) to dispatch_app;

create function public.agent_sessions_access_changed() returns trigger
language plpgsql set search_path = pg_catalog, public, pg_temp as $$
begin
    if tg_op <> 'UPDATE' or new.project_key is distinct from old.project_key or new.person is distinct from old.person
        or new.target_project_keys is distinct from old.target_project_keys or new.placed_by_broker is distinct from old.placed_by_broker
        or new.first_at is distinct from old.first_at or new.seen_before is distinct from old.seen_before then
        perform pg_notify('dispatch_session_access_changed', '');
    end if;
    return null;
end
$$;
revoke all on function public.agent_sessions_access_changed() from public;
create trigger agent_sessions_access_changed after insert or update on public.agent_sessions for each row execute function public.agent_sessions_access_changed();

create or replace function public.events_session_title() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    perform public.priority_members_lock_shared();
    insert into public.session_titles (session_id, title, titled_at, writer_actor)
    values (new.actor->>'id', new.actor->'origin'->>'session_title', new.created_at, new.actor)
    on conflict (session_id) do update
        set title = excluded.title, titled_at = excluded.titled_at, writer_actor = excluded.writer_actor
        where excluded.titled_at > session_titles.titled_at;
    return null;
end
$$;

