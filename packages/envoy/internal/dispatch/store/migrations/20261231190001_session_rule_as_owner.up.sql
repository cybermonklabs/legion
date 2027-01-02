-- 20261231190001_session_rule_as_owner.up.sql: the two functions of the session rule run as the tables' owner, and a row
-- that only a migration made is no record of a session.
--
-- 20261229080513 has both functions run as the owner, because a request is to lose its right to tables that they read.
-- 20261231030353 writes both anew without that, so a database that takes the files in their order needs it again.
--
-- session_clause_visible passes to a full member each session that Dispatch has a record of, and 20261231030353 takes any
-- row of agent_sessions for one. 20261229080511 and 20261229080512 give each listed session a row, also one that never used
-- Dispatch, so this asks dispatch_session_recorded. A limited member gets the same answer as before.
-- A session without a row gives the array {null} there, which ?& passes over.
--
-- This replaces one function and changes the rights of two. It neither reads nor locks any table.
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
revoke all on function public.session_clause_visible(text, jsonb, boolean) from public;
grant execute on function public.session_clause_visible(text, jsonb, boolean) to dispatch_app;
alter function public.session_content_visible(text, jsonb) security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.session_content_visible(text, jsonb) from public;
grant execute on function public.session_content_visible(text, jsonb) to dispatch_app;
