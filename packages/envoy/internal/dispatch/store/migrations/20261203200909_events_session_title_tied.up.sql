-- 20261203200909_events_session_title_tied.up.sql — events_session_title, the trigger function
-- that keeps session_titles in step with events, leaves the title of a claimed session as it is
-- wherever the session rule hides that session from the request's viewer by a tie, or because
-- the tie cannot be known yet (plan D5).
--
-- The function 20261203094538 installs asks store.ClaimedSessionHiddenSQL of the event's actor as
-- that text stood then, which hides a claimed session only where one of its session_projects
-- pairs names a project the viewer does not see. session_titles' policy is the session rule
-- (dispatch_session_visible, over session_clause_visible), and it hides a session in two more
-- cases, where that function writes the title of a session the request does not see, a row the
-- request may not move:
--   - while the deployment holds a private project and session_projects_filled holds no row, the
--     rule hides every session but the viewer's own, since the pairs may not yet name every
--     project a session acted in;
--   - a session with no pair whose listener record (route_roster_session_projects.projects, under
--     the session's id) lists a project the viewer does not see.
--
-- The function now asks ClaimedSessionHiddenSQL as store renders it now: the transaction carries a
-- viewer; the session is not the viewer's own, which only a broker-issued token proves
-- (dispatch.viewer_session, which access.Resolve sets from the request's credential and never from
-- a body); the viewer is not an open viewer of a deployment that holds no private project; and
-- one of three holds: a project is private and session_projects_filled has no row; a
-- session_projects pair names a project the viewer does not see (dispatch_sees_project); or the
-- session has no pair and its listener record lists such a project. Where the test holds it writes
-- nothing, so the title stays the one the session itself stamped, and the write answers as a write
-- of a session no row holds does. Every other event writes the row as before: a session's own
-- write under its broker token, a claimed session tied only to projects the viewer sees, a claimed
-- session that nothing ties to a project (no pair, and no listener record or one that lists
-- nothing), every write of an open viewer while no project is private, and the server's own work
-- on the system pool, which sets no viewer. The body is what store's sessionTitleFunctionBody
-- renders (TestTheSessionTitleTriggerIsTheBodyGoRenders), security definer with search_path pinned
-- to pg_catalog, public and every table and function named by its schema, as before
-- (TestEveryTriggerAndFunctionDeclaresHowItRunsUnderTheRequestRole).
--
-- CREATE OR REPLACE FUNCTION writes the function's row of pg_proc alone, so the census admits the
-- migration at any table size (pgmigrate's catalog-only kinds). It takes no lock on events, on
-- session_titles, on session_projects, on session_projects_filled or on
-- route_roster_session_projects, and it leaves the trigger as it is, which names the function by
-- its oid, so no insert of an event waits for this migration and none runs without the trigger. It
-- neither reads, rewrites nor refuses any row, and the census answers 0. The release before this
-- one runs as the owner and sets no viewer, for which the function writes the row it wrote
-- before, so rollback is an image rollback alone.
--
-- It names no role, so it comes before 20261209203104_dispatch_app_role.

create or replace function public.events_session_title() returns trigger
language plpgsql security definer set search_path = pg_catalog, public as $$
begin
  if /* project access: ClaimedSessionHiddenSQL */ coalesce(nullif(current_setting('dispatch.viewer_open', true), '') is not null
		and (new.actor->>'id') is distinct from public.dispatch_viewer_session()
		and not (public.dispatch_viewer_open() and not public.dispatch_viewer_private())
		and ((public.dispatch_viewer_private() and not exists (
				select 1 from public.session_projects_filled
				offset 0))
			or exists (
				select 1 from public.session_projects tied
				where tied.session_id = (new.actor->>'id') and not public.dispatch_sees_project(tied.project_key)
				offset 0)
			or (not exists (
					select 1 from public.session_projects acted
					where acted.session_id = (new.actor->>'id')
					offset 0)
				and exists (
					select 1 from public.route_roster_session_projects listener
					cross join lateral jsonb_array_elements_text(case when jsonb_typeof(listener.projects->(new.actor->>'id')) = 'array'
						then listener.projects->(new.actor->>'id') else '[]'::jsonb end) as listed (project)
					where listener.id = true and not public.dispatch_sees_project(listed.project)
					offset 0))), false) then
    return null;
  end if;
  insert into public.session_titles (session_id, title, titled_at)
  values (new.actor->>'id', new.actor->'origin'->>'session_title', new.created_at)
  on conflict (session_id) do update
     set title = excluded.title, titled_at = excluded.titled_at
   where excluded.titled_at > session_titles.titled_at;
  return null;
end;
$$;
