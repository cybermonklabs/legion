-- 20261128230943_row_security_search_coverage_project_counts.up.sql — row security on search_coverage_project_counts (class PC of plan D4, plan departure 16, INFRA-6168).
--
-- Class PC: search_coverage_project_counts (20261128230939), through its own project_key by the
-- project rule (dispatch_sees_project('') is false, so '' takes an arm of its own); a row whose
-- project_key is '' counts items of no project (the windows of a conversation's file or of a
-- message on no issue, a conversation's file's versions) and passes an open viewer alone, never a
-- limited member's credential, which is never open (dispatch_viewer_open). Such a row holds no item
-- of any project, so it shows nothing of a hidden one
-- (dispatch://INFRA-6168/comment/13cf7988-37c2-4a4b-8e81-b56aaf9f6284). main's
-- search_coverage_counts, search_coverage_deltas and search_coverage_filled, and
-- search_coverage_project_filled, the fill's one row with no project, have no policy: the request
-- role holds no privilege on main's three (20261208180235_dispatch_app_role revokes them).
--
-- search_coverage_project_counts gets row security, not forced, and one policy named viewer, for
-- all commands and to public, whose USING and WITH CHECK are the same three arms: the statement
-- does not run as the request role (dispatch_request_role), or the viewer is open while no project
-- is private (the R5 fast path), or the class's predicate. Only dispatch_app meets the predicate.
-- The table's owner bypasses row security, which is not forced, so the migrations, the system pool,
-- the counting functions that run as their owner and the release before this one, which runs as
-- the owner, read and write every row as before, and every other role (the read login) passes the
-- first arm. The first two arms each read only the settings and are read once per statement. A
-- policy names no role, so it is made before dispatch_app exists (20261208180235_dispatch_app_role,
-- the last migration of this release, makes it). store.RowSecurityClasses names the table's class
-- and reason, and store.TestEveryTableIsClassedForRowSecurity holds it to the catalog.
--
-- ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes ACCESS
-- EXCLUSIVE on search_coverage_project_counts for the moment it runs, bounded by the runner's
-- lock_timeout and tried again as every lock wait is, and reads no row, so the census admits the
-- migration at any table size (pgmigrate's catalog-only kinds). The table has a migration of its
-- own because each of these migrations takes at most one lock of SHARE or stronger (plan v140,
-- rd-merge condition 10): the migration holds no table while it waits for another, so no request
-- can close a lock cycle with it. The counting triggers take the search coverage tables in both
-- orders inside other writes (the fold writes the delta rows and then the base rows), but this
-- migration holds no other coverage table, so a writer that holds one and waits for this one
-- closes no cycle with it. No row is read, rewritten or refused, and the census answers 0.
-- Rollback is an image rollback: the release before this one runs as the owner and meets no policy.

alter table public.search_coverage_project_counts enable row level security;
create policy viewer on public.search_coverage_project_counts for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (case when search_coverage_project_counts.project_key = '' then (select dispatch_viewer_open())
			else (search_coverage_project_counts.project_key = any((select dispatch_viewer_sees())::text[]) or dispatch_sees_project(search_coverage_project_counts.project_key)) end))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (case when search_coverage_project_counts.project_key = '' then (select dispatch_viewer_open())
			else (search_coverage_project_counts.project_key = any((select dispatch_viewer_sees())::text[]) or dispatch_sees_project(search_coverage_project_counts.project_key)) end));
