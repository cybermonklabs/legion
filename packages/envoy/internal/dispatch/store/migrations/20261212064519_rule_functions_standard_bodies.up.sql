-- 20261212064519_rule_functions_standard_bodies.up.sql — the session rule functions keep their bodies parsed.
--
-- session_clause_visible and session_content_visible held their bodies as text (`as $$ … $$`).
-- PostgreSQL parses a text body each time it plans a statement that calls the function, to see
-- whether it can inline it (it cannot: the body holds subqueries), and its executor parses the body
-- again whenever its cached plan of the function is invalidated (PostgreSQL 18), and at the first
-- call in each statement that calls the function on PostgreSQL 17, the oldest release the
-- deployment accepts. Parsing a table's name opens the table by that name, and opening a table by
-- name first processes the backend's pending cache invalidations, whatever locks the backend
-- holds, so a statement that calls either function can have the backend's catalog caches reset in
-- the middle of its run and read the catalog again. An SQL-standard body
-- (`begin atomic … end`) is parsed once, when the function is created, each name bound then, and
-- stored parsed (pg_proc.prosqlbody, with prosrc empty), so neither the planner nor the executor
-- parses it by name again.
--
-- Each function is created again with its body in a `begin atomic … end`, the same select word
-- for word, which PostgreSQL stores as that select alone (a `return (…)` would store it as a
-- scalar subquery, and each call would plan a Result over an InitPlan besides):
-- session_clause_visible's of migration 20261121165416, and session_content_visible's of
-- migration 20261121192718, which is access.sessionContentFunctionBody as that renders it
-- (access.TestTheContentFunctionIsTheBodyGoRenders compares the stored body with that text).
-- Every other attribute is as it was: the argument names and types, boolean, stable, not strict,
-- parallel unsafe (the default), cost 0.0001, security invoker, and no SET clause. Each name binds
-- under the runner's search_path, whose current schema the runner requires to be public, and each
-- table is named by its schema besides, so a caller's search_path no longer reaches either body.
--
-- A function with a stored body depends on every table and column it reads (pg_depend), and
-- PostgreSQL refuses to drop such a table or column, or to change such a column's type, while the
-- function depends on it; creating the function again with a body that still reads it records the
-- dependency again, and a DROP … CASCADE of such a table or column drops each function that reads
-- it. So a later migration that drops a table or column either function reads first replaces the
-- functions with bodies that do not read it, and one that changes the type of such a column drops
-- the functions, or replaces them with bodies that do not read it, before the type change and
-- creates them again after it, in the same migration.
--
-- This replaces two functions. It neither reads, rewrites nor refuses any row. The release before
-- this one calls the functions by the same names and arguments and gets the same answers, so
-- rollback is an image rollback alone.
create or replace function session_clause_visible(session_id text, viewer jsonb, filled boolean) returns boolean
language sql stable cost 0.0001
begin atomic
    select coalesce(case
        when coalesce(($2->>'all')::boolean, false) or $1 = $2->>'session' then true
        when coalesce(($2->>'open')::boolean, false) then case
            when not coalesce(($2->>'private')::boolean, false) then true
            when not $3 then false
            when exists (
                select 1 from public.session_projects unseen
                where unseen.session_id = $1 and not (($2->'sees') ? unseen.project_key)
                offset 0
            ) then false
            when exists (
                select 1 from public.session_projects acted where acted.session_id = $1
                offset 0
            ) then true
            else coalesce((
                select listener.projects from public.route_roster_session_projects listener where listener.id = true
            )->$1 <@ ($2->'sees'), false)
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
    end, false)
;
end;

create or replace function session_content_visible(session_id text, viewer jsonb) returns boolean
language sql stable cost 0.0001
begin atomic
select coalesce(not exists (
				select 1 from public.session_projects unseen
				where unseen.session_id = $1 and not (($2->'sees') ? unseen.project_key)
				offset 0)
			and not exists (
				select 1 from public.session_reached_projects reached
				where reached.session_id = $1 and not (($2->'sees') ? reached.project_key)
				offset 0)
			and case when coalesce((select listener.projects from public.route_roster_session_projects listener join public.route_roster roster on roster.id = listener.id where listener.id = true and roster.expires_at > now()) ? $1, false) then
				((select listener.projects from public.route_roster_session_projects listener join public.route_roster roster on roster.id = listener.id where listener.id = true and roster.expires_at > now())->$1) <@ ($2->'sees')
				and ((coalesce(($2::jsonb->>'open')::boolean, false)
						and exists (select 1 from public.session_projects_filled offset 0)
						and (jsonb_array_length((select listener.projects from public.route_roster_session_projects listener join public.route_roster roster on roster.id = listener.id where listener.id = true and roster.expires_at > now())->$1) > 0
							or exists (select 1 from public.session_projects acted where acted.session_id = $1 offset 0)))
					or (not coalesce(($2::jsonb->>'open')::boolean, false) and (exists (
				select 1 from public.session_owners tied
				where tied.session_id = $1 and tied.login = $2::jsonb->>'person'
				offset 0)
			and not exists (
				select 1 from public.session_owners tied
				where tied.session_id = $1 and tied.login is distinct from $2::jsonb->>'person'
				offset 0))))
			else
				(coalesce(($2::jsonb->>'open')::boolean, false)
					and exists (select 1 from public.session_projects_filled offset 0)
					and exists (select 1 from public.session_owners tied where tied.session_id = $1 offset 0)
					and not exists (
						select 1 from public.session_owners tied
						join public.projects hidden on hidden.visibility = 'private' and not (($2->'sees') ? hidden.key)
						left join public.people tied_person on tied_person.email = tied.login
						where tied.session_id = $1 and /* project access: PersonSeesProjectSQL */ (hidden.owner = tied.login
		or exists (
			select 1 from public.project_access listed
			where listed.project_key = hidden.key and listed.principal_kind = 'person' and listed.principal = tied.login
			offset 0)
		or exists (
			select 1
			from public.project_access listed
			join public.access_group_members member on member.group_name = listed.principal
			join public.people full_member on full_member.email = member.person and full_member.member_kind = 'full'
			where listed.project_key = hidden.key and listed.principal_kind = 'group' and member.person = tied.login
			offset 0)
		or (hidden.visibility = 'public' and tied_person.member_kind = 'full'))
						offset 0))
				or (not coalesce(($2::jsonb->>'open')::boolean, false) and (exists (
				select 1 from public.session_owners tied
				where tied.session_id = $1 and tied.login = $2::jsonb->>'person'
				offset 0)
			and not exists (
				select 1 from public.session_owners tied
				where tied.session_id = $1 and tied.login is distinct from $2::jsonb->>'person'
				offset 0)) and not exists (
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
			join public.people full_member on full_member.email = member.person and full_member.member_kind = 'full'
			where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = $2::jsonb->>'person'
			offset 0)
		or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0))
			end, false)
;
end;
