-- 20261231030353_full_member_session_rule.up.sql: which agent sessions a full member sees while a project is private.
--
-- session_clause_visible hides a session from a full member when a record of it names a project
-- that the member does not see, and otherwise passes each session that Dispatch has a record of.
-- session_content_visible asks it for a full member. For a limited member both answer as before.
-- packages/envoy/ARCHITECTURE.md gives the reasons.
-- An agent without a row in agent_sessions gives the array {null} there, which ?& passes over.
--
-- This replaces two functions. It neither reads nor locks any table. The release before this one
-- calls them by the same names and arguments, so the way back is an image rollback alone.
create or replace function session_clause_visible(session_id text, viewer jsonb, filled boolean) returns boolean
language sql stable cost 0.0001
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
                    and (written.unseen is not null or used.id is not null or exists (
                        select 1 from public.session_owners tied where tied.session_id = $1
                        offset 0
                    ))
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

create or replace function session_content_visible(session_id text, viewer jsonb) returns boolean
language sql stable cost 0.0001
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
