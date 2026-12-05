-- 20261128165637_row_security_sessions.up.sql — row security on a session's rows and the listener's answer (classes S and RR of plan D4, INFRA-6168).
--
-- Class S: a row of a session passes dispatch_session_visible over its session_id
-- (access.SessionClause over dispatch_viewer()). Class RR: the listener's answer (route_roster and
-- its projection, one row of every session's projects) passes an open viewer; the rule functions
-- read it as its owner.
--
-- Each table below gets row security, not forced, and one policy named viewer, for all commands
-- and to public, whose USING and WITH CHECK are the same three arms: the statement does not run as
-- the request role (dispatch_request_role), or the viewer is open while no project is private
-- (the R5 fast path), or the class's non-inlined owner-run predicate. Only dispatch_app meets the
-- predicate. The table's owner bypasses row security, which is not forced, so the migrations, the
-- system pool and the release before this one, which run as the owner, read and write every row as
-- before, and every other role (the read login) passes the first arm. The first two arms each read
-- only the settings and are read once per statement. A policy names no role, so it is made before
-- dispatch_app exists (the last migration of this release makes it). store.RowSecurityClasses
-- names each table's class and reason, and store.TestEveryTableIsClassedForRowSecurity holds them
-- to the catalog.
--
-- ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes ACCESS
-- EXCLUSIVE on its table for the moment it runs, bounded by the runner's lock_timeout and tried
-- again as every lock wait is, and reads no row, so the census admits the migration at any table
-- size (pgmigrate's catalog-only kinds). One class group per migration keeps the locks each holds
-- few and short against the release before this one's traffic. No row is read, rewritten or
-- refused, and the census answers 0. Rollback is an image rollback: the release before this one
-- runs as the owner and meets no policy.

alter table public.session_projects enable row level security;
create policy viewer on public.session_projects for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_session_visible(session_projects.session_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_session_visible(session_projects.session_id));

alter table public.session_reached_projects enable row level security;
create policy viewer on public.session_reached_projects for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_session_visible(session_reached_projects.session_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_session_visible(session_reached_projects.session_id));

alter table public.session_owners enable row level security;
create policy viewer on public.session_owners for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_session_visible(session_owners.session_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_session_visible(session_owners.session_id));

alter table public.session_titles enable row level security;
create policy viewer on public.session_titles for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_session_visible(session_titles.session_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_session_visible(session_titles.session_id));

alter table public.user_agent_state enable row level security;
create policy viewer on public.user_agent_state for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_session_visible(user_agent_state.session_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_session_visible(user_agent_state.session_id));

alter table public.user_agent_read enable row level security;
create policy viewer on public.user_agent_read for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_session_visible(user_agent_read.session_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_session_visible(user_agent_read.session_id));

alter table public.user_agent_reply_read enable row level security;
create policy viewer on public.user_agent_reply_read for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_session_visible(user_agent_reply_read.session_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_session_visible(user_agent_reply_read.session_id));

alter table public.user_agent_pin enable row level security;
create policy viewer on public.user_agent_pin for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_session_visible(user_agent_pin.session_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_session_visible(user_agent_pin.session_id));

alter table public.delivery_session_group_members enable row level security;
create policy viewer on public.delivery_session_group_members for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_session_visible(delivery_session_group_members.session_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_session_visible(delivery_session_group_members.session_id));

alter table public.route_roster enable row level security;
create policy viewer on public.route_roster for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (select dispatch_viewer_open()))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (select dispatch_viewer_open()));

alter table public.route_roster_session_projects enable row level security;
create policy viewer on public.route_roster_session_projects for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (select dispatch_viewer_open()))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (select dispatch_viewer_open()));
