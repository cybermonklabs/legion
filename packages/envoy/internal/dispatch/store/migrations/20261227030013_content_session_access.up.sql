-- Session identity uses its immutable initial project; transcript access additionally covers cumulative credential projects.
-- agent_sessions.person is no proof that nobody else used the session, so a session of no project is a limited member's
-- own only where dispatch_session_reader_person says so. The person is compared first, so that a list of many sessions
-- reads the history only for those of the caller. A session that the caller's credential proves sees its own identity
-- whatever the history says; its transcript can hold another person's words, so that proof does not open it.
-- A transcript counts a project's name only while the project exists, so deleting a project would open what it had closed.
-- A metadata change announces access before commit, while an unchanged heartbeat sends no notification.
set local lock_timeout = '500ms';
create or replace function public.session_clause_visible(session_id text, viewer jsonb, filled boolean) returns boolean
language sql stable security definer cost 0.0001 set search_path = pg_catalog, public, pg_temp
begin atomic
select coalesce((
        select case when held.project_key is null then
            coalesce(($2->>'open')::boolean, false) or held.id = $2->>'session'
            or held.person = $2->>'person' and public.dispatch_session_reader_person(held.person, held.first_at, held.seen_before) is not null
        else ($2->'sees') ? held.project_key end
        from public.agent_sessions held where held.id = $1
    ), coalesce(($2->>'open')::boolean, false));
end;
revoke all on function public.session_clause_visible(text, jsonb, boolean) from public;
grant execute on function public.session_clause_visible(text, jsonb, boolean) to dispatch_app;

create or replace function public.session_content_visible(session_id text, viewer jsonb) returns boolean
language sql stable security definer cost 0.0001 set search_path = pg_catalog, public, pg_temp
begin atomic
select coalesce((
        select (coalesce(($2->>'open')::boolean, false)
                or held.person = $2->>'person' and public.dispatch_session_reader_person(held.person, held.first_at, held.seen_before) is not null)
            and (held.project_key is null or ($2->'sees') ? held.project_key)
            and not exists (
                select from unnest(held.target_project_keys) project(key)
                where not coalesce(($2->'sees') ? project.key, false)
                    and exists (select from public.projects known where known.key = project.key offset 0))
        from public.agent_sessions held where held.id = $1
    ), false);
end;
revoke all on function public.session_content_visible(text, jsonb) from public;
grant execute on function public.session_content_visible(text, jsonb) to dispatch_app;

create function public.session_title_readable(session_id text, viewer jsonb) returns table(present boolean, title text)
language sql stable security definer set search_path = pg_catalog, public, pg_temp
as $$
    select true, case when held.project_key is not null and ($2->'sees') ? held.project_key
        or held.project_key is null and (coalesce(($2->>'open')::boolean, false) or held.owner is not null and held.parties && array['person:' || ($2->>'person')])
        then held.title end
    from public.session_titles held where held.session_id = $1
$$;
revoke all on function public.session_title_readable(text, jsonb) from public;
grant execute on function public.session_title_readable(text, jsonb) to dispatch_app;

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

