-- 20261201053000_project_private_announced.up.sql — a switch to private notifies dispatch_access_changed.
--
-- record_project_made_private (migration 20261121200500, made security definer by
-- 20261128165628) records, at the commit of a transaction that switched a project from public to
-- private, the project as reached (session_reached_projects) for every session whose stored
-- listener list names it, and notified nothing. A switch that access.SetVisibility makes notifies
-- dispatch_access_changed (store.AccessChangedChannel) itself, on which each Dispatch process
-- forgets every session's remembered reached projects (api.Background.ForgetSessionReach); a
-- switch made by an SQL statement alone was heard by no process, so each process went on skipping
-- a project it had seen in a session's token list while the project was public, and never
-- recorded it as reached from the session's next token. The replacement notifies
-- dispatch_access_changed too, so every way of switching a project to private is heard, and each
-- process forgets its reach memory. Postgres delivers the identical notifications of one
-- transaction once, so a switch SetVisibility makes is still heard once.
--
-- Its body is access.projectMadePrivateFunctionBody as that renders it:
-- access.TestTheMadePrivateTriggerIsTheBodyGoRenders fails while the function a migrated database
-- holds differs from that text. CREATE OR REPLACE resets what it does not state, so it states
-- security definer and search_path pinned to pg_catalog, public, as 20261128165628 set them.
--
-- This replaces a function. It neither reads, rewrites nor refuses any row, and the census
-- answers 0. The release before this one has no handler of dispatch_access_changed: its
-- cmd/dispatch listens on no store.AccessChangedChannel, and a notice no process listens for
-- does nothing. The function records the same pairs as before, so rollback is an image rollback
-- alone, which leaves this function in place.
create or replace function public.record_project_made_private() returns trigger
language plpgsql security definer set search_path = pg_catalog, public
as $$
begin
	insert into public.session_reached_projects (session_id, project_key)
	select distinct held.session, new.key
	from public.route_roster_session_projects listener
	cross join lateral jsonb_each(listener.projects) as held (session, projects)
	where listener.id = true and held.session <> ''
		and jsonb_typeof(held.projects) = 'array' and held.projects ? new.key
		and not exists (
			select 1 from public.session_reached_projects recorded
			where recorded.session_id = held.session and recorded.project_key = new.key);
	perform pg_notify('dispatch_access_changed', '');
	return null;
end
$$;
