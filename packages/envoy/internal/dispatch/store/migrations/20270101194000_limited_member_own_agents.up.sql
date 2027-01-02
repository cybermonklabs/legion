-- 20270101194000_limited_member_own_agents.up.sql: a limited member is passed the agents of their own person alone.
--
-- Of somebody else's agent they see its id, its kind and whom it works for, on an item that they may read, and no list names
-- it. For every other reader both functions answer as before.
-- A private project that the reader does not see hides their own agent too.
--
-- session_addressed_visible says which agents such a reader may write to and read the answers of: their own, and each other
-- one that used a login for a project that they see. A private project that they do not see hides an agent here too. A reader
-- who sees less than their person is passed none, because an answer can hold whatever the person may see. An open reader is
-- passed none here: session_clause_visible says all for them.
--
-- This replaces two functions and makes one. It neither reads nor locks any table.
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
        when not exists (select from public.agent_sessions used where used.id = $1 and used.person = $2->>'person' offset 0)
            and not (select coalesce(bool_and(newest.login = $2->>'person'), false) from (
                select login, first_at from public.session_owners
                where session_id = $1 order by first_at desc fetch first row with ties
            ) newest) then false
        else not coalesce(($2->>'private')::boolean, false) or not exists (
            select from (
                select placed.project_key from public.session_projects placed where placed.session_id = $1
                union all
                select reached.project_key from public.session_reached_projects reached where reached.session_id = $1
                union all
                select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = $1
            ) held
            join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
            where not (($2->'sees') ? held.project_key)
            offset 0
        )
    end, false);
end;

create or replace function public.dispatch_session_hidden(session_id text, viewer jsonb) returns boolean
language sql stable security definer cost 0.0001 set search_path = pg_catalog, public, pg_temp
begin atomic
    select reader.blind or not reader.every_row and $1 is distinct from reader.session and (
        reader.unseen or exists (
            select from public.session_projects placed
            where placed.session_id = $1 and public.dispatch_project_hidden_private(placed.project_key, reader.sees)
            offset 0
        ) or exists (
            select from public.session_reached_projects reached
            where reached.session_id = $1 and public.dispatch_project_hidden_private(reached.project_key, reader.sees)
            offset 0
        ) or exists (
            select from public.agent_sessions used
            cross join lateral unnest(used.target_project_keys || used.project_key) held (project_key)
            where used.id = $1 and public.dispatch_project_hidden_private(held.project_key, reader.sees)
            offset 0
        ))
    from (
        select
            viewer.*,
            not viewer.open and not public.session_clause_visible(
                $1, jsonb_build_object('session', viewer.session, 'person', viewer.person, 'sees', to_jsonb(viewer.sees), 'private', viewer.private),
                exists (select from public.session_projects_filled offset 0)
            ) as unseen
        from (
            select
                role.request and nullif(current_setting('dispatch.viewer_open', true), '') is null as blind,
                not role.request and coalesce(($2->>'all')::boolean, false) as every_row,
                case when role.request then public.dispatch_viewer_open() else coalesce(($2->>'open')::boolean, false) end as open,
                case when role.request then public.dispatch_privacy_active() else coalesce(($2->>'private')::boolean, false) end as private,
                case when role.request then public.dispatch_viewer_session() else $2->>'session' end as session,
                case when role.request then public.dispatch_viewer_person() else $2->>'person' end as person,
                case when role.request then coalesce(string_to_array(nullif(current_setting('dispatch.viewer_sees', true), ''), ','), '{}')
                    else array(select jsonb_array_elements_text($2->'sees')) end as sees
            from (select public.dispatch_request_role() as request offset 0) role
            offset 0
        ) viewer
        offset 0
    ) reader;
end;
revoke all on function public.dispatch_session_hidden(text, jsonb) from public;
grant execute on function public.dispatch_session_hidden(text, jsonb) to dispatch_app;

create function public.session_addressed_visible(session_id text, viewer jsonb) returns boolean
language sql stable security definer cost 0.0001 set search_path = pg_catalog, public, pg_temp
begin atomic
    select coalesce(not reader.open and (
        public.session_clause_visible($1, $2, reader.filled)
        or exists (
            select from public.agent_sessions used
            where used.id = $1 and used.target_project_keys && reader.sees
            offset 0
        ) and (not reader.private or reader.filled and not exists (
            select from (
                select placed.project_key from public.session_projects placed where placed.session_id = $1
                union all
                select reached.project_key from public.session_reached_projects reached where reached.session_id = $1
                union all
                select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = $1
            ) held
            join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
            where not (held.project_key = any(reader.sees))
            offset 0
        ))
    ) and not exists (
            select 1 from public.projects seen
            left join public.people viewer_person on viewer_person.email = reader.person
            where not (seen.key = any(reader.sees)) and /* project access: PersonSeesProjectSQL */ (seen.owner = reader.person
                or exists (
                    select 1 from public.project_access listed
                    where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person
                    offset 0)
                or exists (
                    select 1
                    from public.project_access listed
                    join public.access_group_members member on member.group_name = listed.principal
                    where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person
                    offset 0)
                or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
            offset 0
        ), false)
    from (
        select
            coalesce(($2->>'open')::boolean, false) as open,
            coalesce(($2->>'private')::boolean, false) as private,
            $2->>'person' as person,
            array(select jsonb_array_elements_text($2->'sees')) as sees,
            exists (select from public.session_projects_filled offset 0) as filled
        offset 0
    ) reader;
end;
revoke all on function public.session_addressed_visible(text, jsonb) from public;
grant execute on function public.session_addressed_visible(text, jsonb) to dispatch_app;
