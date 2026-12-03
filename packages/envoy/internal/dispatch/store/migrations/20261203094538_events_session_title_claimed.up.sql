-- 20261203094538_events_session_title_claimed.up.sql — events_session_title, the trigger function
-- that keeps session_titles in step with events, leaves the title of a claimed session that the
-- request's viewer does not see as it is (plan D5).
--
-- events_session_title runs as its owner (20261202060310) and upserts, at the commit of every
-- write that appends an event of a session actor whose origin carries a session_title, that
-- session's row of session_titles. A shared-token or personal-token request names its session in
-- its body, and that claim proves nothing about whose the session is. So a caller who knew the id
-- of a session tied to a private project it does not see moved that session's stored title, a row
-- session_titles' policy hides from it (dispatch_session_visible), by naming the session in any
-- write that appends an event.
--
-- The function now first asks store.ClaimedSessionHiddenSQL of the event's actor, the one test an
-- owner section keyed on a claimed session takes (store.ClaimedSessionHidden asks the same text in
-- Go): the transaction carries a viewer; the session is not the viewer's own, which only a
-- broker-issued token proves (dispatch.viewer_session, which access.Resolve sets from the
-- request's credential and never from a body); the viewer is not an open viewer of a deployment
-- that holds no private project; and one of the session's session_projects pairs names a project
-- the viewer does not see (dispatch_sees_project). Where all four hold it writes nothing, so the
-- title stays the one the session itself stamped, and the write answers as a write of a session
-- no row holds does. Every other event writes the row as before: a session's own write under its
-- broker token, a claimed session tied to no project or only to projects the viewer sees, every
-- write of an open viewer while no project is private, and the server's own work on the system
-- pool, which sets no viewer. The body is what store's sessionTitleFunctionBody renders
-- (TestTheSessionTitleTriggerIsTheBodyGoRenders), security definer with search_path pinned to
-- pg_catalog, public and every table and function named by its schema, as before
-- (TestEveryTriggerAndFunctionDeclaresHowItRunsUnderTheRequestRole).
--
-- CREATE OR REPLACE FUNCTION writes the function's row of pg_proc alone, so the census admits the
-- migration at any table size (pgmigrate's catalog-only kinds). It takes no lock on events, on
-- session_titles or on session_projects, and it leaves the trigger as it is, which names the
-- function by its oid, so no insert of an event waits for this migration and none runs without the
-- trigger. It neither reads, rewrites nor refuses any row, and the census answers 0. The release
-- before this one runs as the owner and sets no viewer, for which the function writes the row it
-- wrote before, so rollback is an image rollback alone.
--
-- It names no role, so it comes before 20261203222853_dispatch_app_role.

create or replace function public.events_session_title() returns trigger
language plpgsql security definer set search_path = pg_catalog, public as $$
begin
  if /* project access: ClaimedSessionHiddenSQL */ coalesce(nullif(current_setting('dispatch.viewer_open', true), '') is not null
		and (new.actor->>'id') is distinct from public.dispatch_viewer_session()
		and not (public.dispatch_viewer_open() and not public.dispatch_viewer_private())
		and exists (
			select 1 from public.session_projects tied
			where tied.session_id = (new.actor->>'id') and not public.dispatch_sees_project(tied.project_key)
			offset 0), false) then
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
