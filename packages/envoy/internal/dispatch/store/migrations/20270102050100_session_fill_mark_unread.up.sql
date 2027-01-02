-- No stored function asks session_projects_filled any more.
--
-- Its one row says that session_projects holds the projects of every act from before the triggers that write them. That fill
-- has ended, so each function passes true where it asked for the row. session_clause_visible keeps its argument, because a
-- build before this one still asks for the row and passes what it finds.
--
-- The table and its row stay for those builds. This replaces four functions. It neither reads nor locks any table.
--
-- session_content_visible only reads, and a search asks it of each row that a scan found. So it is parallel safe here, also where
-- an earlier file marked it: create or replace without the words would take the mark away.
create or replace function public.session_content_visible(session_id text, viewer jsonb) returns boolean
language sql stable security definer parallel safe cost 0.0001 set search_path = pg_catalog, public, pg_temp
begin atomic
    select case when coalesce(($2::jsonb->>'open')::boolean, false) then
        public.session_clause_visible($1, $2, true)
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
                true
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

create or replace function public.session_addressed_visible(session_id text, viewer jsonb) returns boolean
language sql stable security definer cost 0.0001 set search_path = pg_catalog, public, pg_temp
begin atomic
    select coalesce(not reader.open and (
        public.session_clause_visible($1, $2, true)
        or exists (
            select from public.agent_sessions used
            where used.id = $1 and used.target_project_keys && reader.sees
            offset 0
        ) and (not reader.private or not exists (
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
            array(select jsonb_array_elements_text($2->'sees')) as sees
        offset 0
    ) reader;
end;

create or replace function public.dispatch_role_held_hidden(asked text, reader jsonb) returns boolean
language sql stable security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select coalesce(not bool_or(public.session_clause_visible(holder.to_id, reader, true)), false)
    from public.graph_tuples holder
   where holder.from_kind = 'role' and holder.from_id = asked and holder.kind = 'held_by'
     and holder.to_kind = 'session' and holder.asserted
     and not exists (
       select from public.graph_tuples later
        where later.from_kind = holder.from_kind and later.from_id = holder.from_id
          and later.kind = holder.kind and later.to_kind = holder.to_kind
          and later.to_id = holder.to_id and later.seq > holder.seq)
$$;
