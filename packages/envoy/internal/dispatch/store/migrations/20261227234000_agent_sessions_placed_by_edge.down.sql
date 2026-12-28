-- Run by hand, after no process of the build that writes the column serves: each session use that it records names it.
-- A session that only an edge listener has reported then counts as placed by a proven use.
-- The function is made in a do block, because a runner that sends one statement at a time ends one at the semicolon in
-- the function's body.
do $$
begin
  execute $function$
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
end
$function$;
end
$$;
alter table public.agent_sessions drop column placed_by_edge;
