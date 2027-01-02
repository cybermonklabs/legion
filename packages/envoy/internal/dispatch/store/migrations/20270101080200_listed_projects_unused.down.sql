-- The next write of route_roster fills route_roster_session_projects again. Until then the table holds the list as it stood
-- when the up file ran.
--
-- PUBLIC gets no EXECUTE on the function that this makes.
--
-- It refuses, before it changes anything, once 20270101194000_limited_member_own_agents is applied. The two functions below
-- would take the place of that migration's rule for a limited member, and the next deploy would leave it so.
--
-- Writes to route_roster queue behind the lock that create trigger waits for, so the wait ends after 500 ms. Run the file
-- again when it does.
set local lock_timeout = '500ms';

do $$
begin
    if exists (select from public.schema_migrations where version = 20270101194000) then
        raise exception using errcode = 'object_not_in_prerequisite_state',
            message = '20270101194000_limited_member_own_agents is applied, and this file holds an older rule for a limited member; keep this schema and roll back the image alone';
    end if;
end
$$;

create or replace function public.session_clause_visible(session_id text, viewer jsonb, filled boolean) returns boolean
language sql stable security definer cost 0.0001 set search_path = pg_catalog, public, pg_temp
begin atomic
    select coalesce(case
        when coalesce(($2->>'all')::boolean, false) or $1 = $2->>'session' then true
        when coalesce(($2->>'open')::boolean, false) then case
            when not coalesce(($2->>'private')::boolean, false) then true
            when not $3 or octet_length($1) > 1024 then false
            else (
                select not coalesce(written.unseen, false)
                    and ($2->'sees') ?& (used.target_project_keys || used.project_key)
                    and not exists (
                        select 1 from public.session_reached_projects reached
                        where reached.session_id = $1 and not (($2->'sees') ? reached.project_key)
                        offset 0
                    )
                    and coalesce((
                        select listener.projects from public.route_roster_session_projects listener where listener.id = true
                    )->$1 <@ ($2->'sees'), true)
                    and (written.unseen is not null or public.dispatch_session_recorded($1))
                from (
                    select bool_or(not (($2->'sees') ? acted.project_key)) as unseen
                    from public.session_projects acted where acted.session_id = $1
                ) written
                left join public.agent_sessions used on used.id = $1
            )
        end
        when coalesce(($2->>'private')::boolean, false) and not $3 then false
        when exists (
            select 1 from public.session_projects acted
            where acted.session_id = $1 and ($2->'sees') ? acted.project_key
            offset 0
        ) then
            not coalesce(($2->>'private')::boolean, false) or not exists (
                select 1 from public.session_projects unseen
                join public.projects hidden on hidden.key = unseen.project_key and hidden.visibility = 'private'
                where unseen.session_id = $1 and not (($2->'sees') ? unseen.project_key)
                offset 0
            )
        when coalesce(($2->>'private')::boolean, false) and not exists (
            select 1 from public.session_projects acted where acted.session_id = $1
            offset 0
        ) then
            coalesce((
                select record.listed <> '[]'::jsonb and record.listed <@ ($2->'sees')
                from (
                    select listener.projects->$1 as listed
                    from public.route_roster_session_projects listener where listener.id = true
                ) record
            ), false)
        else false
    end, false);
end;

create or replace function public.session_content_visible(session_id text, viewer jsonb) returns boolean
language sql stable security definer cost 0.0001 set search_path = pg_catalog, public, pg_temp
begin atomic
    select case when coalesce(($2::jsonb->>'open')::boolean, false) then
        public.session_clause_visible($1, $2, exists (select 1 from public.session_projects_filled offset 0))
    else coalesce(
        not exists (
            select 1 from public.session_projects unseen
            where unseen.session_id = $1 and not (($2->'sees') ? unseen.project_key)
            offset 0
        ) and not exists (
            select 1 from public.session_reached_projects reached
            where reached.session_id = $1 and not (($2->'sees') ? reached.project_key)
            offset 0
        ) and case
            when coalesce((select listener.projects from public.route_roster_session_projects listener join public.route_roster roster on roster.id = listener.id where listener.id = true and roster.expires_at > now()) ? $1, false) then
                ((select listener.projects from public.route_roster_session_projects listener join public.route_roster roster on roster.id = listener.id where listener.id = true and roster.expires_at > now())->$1) <@ ($2->'sees')
                and (exists (
                    select 1 from public.session_owners tied
                    where tied.session_id = $1 and tied.login = $2::jsonb->>'person'
                    offset 0
                ) and not exists (
                    select 1 from public.session_owners tied
                    where tied.session_id = $1 and tied.login is distinct from $2::jsonb->>'person'
                    offset 0
                ))
            else
                (exists (
                    select 1 from public.session_owners tied
                    where tied.session_id = $1 and tied.login = $2::jsonb->>'person'
                    offset 0
                ) and not exists (
                    select 1 from public.session_owners tied
                    where tied.session_id = $1 and tied.login is distinct from $2::jsonb->>'person'
                    offset 0
                ))
                and not exists (
                    select 1 from public.projects seen
                    left join public.people viewer_person on viewer_person.email = $2::jsonb->>'person'
                    where not (($2->'sees') ? seen.key) and /* project access: PersonSeesProjectSQL */ (seen.owner = $2::jsonb->>'person'
                        or exists (
                            select 1 from public.project_access listed
                            where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = $2::jsonb->>'person'
                            offset 0)
                        or exists (
                            select 1
                            from public.project_access listed
                            join public.access_group_members member on member.group_name = listed.principal
                            where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = $2::jsonb->>'person'
                            offset 0)
                        or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
                    offset 0)
        end, false)
    end;
end;

create or replace function public.record_project_made_private() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
	insert into public.session_reached_projects (session_id, project_key)
	select distinct held.session, new.key
	from public.route_roster_session_projects listener
	cross join lateral jsonb_each(listener.projects) as held (session, projects)
	where listener.id = true and held.session <> ''
		and jsonb_typeof(held.projects) = 'array' and held.projects ? new.key
		and not exists (
			select 1 from public.session_reached_projects recorded
			where recorded.session_id = held.session and recorded.project_key = new.key);
	return null;
end
$$;

create function public.sync_route_roster_session_projects() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    insert into public.route_roster_session_projects (id, projects)
    values (new.id, coalesce((
        select jsonb_object_agg(listed->>'session_id', listed->'projects')
        from jsonb_array_elements(new.sessions) listed
        where listed->>'session_id' is not null and jsonb_typeof(listed->'projects') = 'array'
    ), '{}'::jsonb))
    on conflict (id) do update set projects = excluded.projects;

    insert into public.session_reached_projects (session_id, project_key)
    select distinct listed->>'session_id', named.key
    from jsonb_array_elements(new.sessions) listed
    cross join lateral jsonb_array_elements_text(
        case when jsonb_typeof(listed->'projects') = 'array' then listed->'projects' else '[]'::jsonb end
    ) as listed_project (key)
    join public.projects named on named.key = listed_project.key and named.visibility = 'private'
    where coalesce(listed->>'session_id', '') <> ''
        and not exists (
            select 1 from public.session_reached_projects recorded
            where recorded.session_id = listed->>'session_id' and recorded.project_key = named.key);
    return new;
end
$$;
revoke execute on function public.sync_route_roster_session_projects() from public;

create trigger route_roster_session_projects_sync after insert or update of sessions on public.route_roster
for each row execute function public.sync_route_roster_session_projects();

delete from public.schema_migrations where version = 20270101080200;
