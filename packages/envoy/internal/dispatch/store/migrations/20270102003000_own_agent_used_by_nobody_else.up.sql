-- 20270102003000_own_agent_used_by_nobody_else.up.sql: a limited member reads the whole conversation with an agent only where nobody else used it.
--
-- session_owners knows the logins of the sign-in service alone, so the agent's row in agent_sessions has to name the member
-- too: each credential that uses an agent leaves its person there, one with a token that Dispatch made as well. A project that
-- such a credential named and the member does not see closes the conversation.
--
-- The row alone opens nothing. A token that Dispatch made only names its agent, and whoever names one first stands in its row.
--
-- A full member's answers stay as they are. No row keeps what either function answered.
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
        ) and exists (
            select 1 from public.session_owners tied
            where tied.session_id = $1 and tied.login = $2::jsonb->>'person'
            offset 0
        ) and exists (
            select 1 from public.agent_sessions held
            where held.id = $1 and public.dispatch_session_reader_person(held.person, held.first_at, held.seen_before) = $2::jsonb->>'person'
                and not exists (
                    select 1 from unnest(held.target_project_keys || held.project_key) named(key)
                    where not (($2->'sees') ? named.key) and exists (select 1 from public.projects known where known.key = named.key offset 0)
                    offset 0)
            offset 0
        ) and not exists (
            select 1 from public.session_owners tied
            where tied.session_id = $1 and tied.login is distinct from $2::jsonb->>'person'
            offset 0
        ) and not exists (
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
            offset 0
        ), false)
    end;
end;

create or replace function public.dispatch_session_content_visible(session_id text) returns boolean
language sql stable security definer cost 0.0001 set search_path = pg_catalog, public, pg_temp
begin atomic
select coalesce((
        select (public.dispatch_viewer_open() and (public.dispatch_session_recorded(held.id) or not public.dispatch_privacy_active())
                or held.person = public.dispatch_viewer_person() and public.dispatch_session_reader_person(held.person, held.first_at, held.seen_before) is not null
                    and (select bool_and(tied.login = public.dispatch_viewer_person()) from public.session_owners tied where tied.session_id = $1))
            and (held.project_key is null or public.dispatch_viewer_sees(held.project_key))
            and not exists (
                select from unnest(held.target_project_keys) project(key)
                where not public.dispatch_viewer_sees(project.key)
                    and exists (select from public.projects known where known.key = project.key offset 0))
        from public.agent_sessions held where held.id = $1
    ), false);
end;
