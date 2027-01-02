-- 20270101080200_listed_projects_unused.up.sql: nothing reads or writes route_roster_session_projects any more.
--
-- The session rule asks what Dispatch recorded itself: the projects where a session wrote, those that it reached and those
-- of a credential that it used. So session_clause_visible and session_content_visible lose their read of the listener's list,
-- and no write of route_roster fills the list again.
--
-- The table and its row stay for the migration of the next release that drops them. A server of the release before this one
-- still reads the table, and finds the list as it stands when this file commits.
--
-- The trigger projects_made_private_reached stays and calls a function that does nothing, because drop trigger takes ACCESS
-- EXCLUSIVE on projects, which every request reads. The migration that drops the table drops that trigger and
-- record_project_made_private too.
--
-- The three functions come first, because replacing them locks no table. drop trigger takes ACCESS EXCLUSIVE on route_roster,
-- for a change of the catalog alone. Open transactions can delay that lock and queue later readers and writers behind it, so
-- the wait ends after 500 ms and the runner tries again.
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
        ) and (exists (
            select 1 from public.session_owners tied
            where tied.session_id = $1 and tied.login = $2::jsonb->>'person'
            offset 0
        ) and not exists (
            select 1 from public.session_owners tied
            where tied.session_id = $1 and tied.login is distinct from $2::jsonb->>'person'
            offset 0
        )) and not exists (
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

create or replace function public.record_project_made_private() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
	return null;
end
$$;

set local lock_timeout = '500ms';
drop trigger route_roster_session_projects_sync on public.route_roster;
-- squawk-ignore ban-drop-function
drop function public.sync_route_roster_session_projects();
