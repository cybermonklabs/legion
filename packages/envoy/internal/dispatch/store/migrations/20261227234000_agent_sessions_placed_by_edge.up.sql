-- 20261227220000_agent_sessions_placed_by_edge.up.sql — whether only an edge listener has reported a session.
--
-- placed_by_edge is true in a row that the report of an edge listener made, until the first use by a credential that
-- the secrets broker issued for the session and that no edge listener reports. An edge listener stands at a public
-- address, and whoever breaks into it can report any session. So until then the row hides the session and shows
-- nothing: project_key takes the session from everyone outside that project, and session_content_visible answers
-- false for everyone. That use decides the row as if there were none.
--
-- The default is a constant, so the column writes no stored row again. The release before names the column nowhere,
-- and each row that it makes holds false. An image rollback leaves the column and the function in place.
set local lock_timeout = '500ms';

alter table public.agent_sessions add column placed_by_edge boolean not null default false;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (placed_by_edge) on public.agent_sessions to dispatch_reader;
  end if;
end
$$;

create or replace function public.session_content_visible(session_id text, viewer jsonb) returns boolean
language sql stable security definer cost 0.0001 set search_path = pg_catalog, public, pg_temp
begin atomic
select coalesce((
        select not held.placed_by_edge
            and (coalesce(($2->>'open')::boolean, false)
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
