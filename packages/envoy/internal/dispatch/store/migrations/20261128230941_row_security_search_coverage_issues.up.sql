-- 20261128230941_row_security_search_coverage_issues.up.sql — row security on search_coverage_issues (class I, store.RowSecurityIssue).
--
-- Class I: search_coverage_issues (20261124011834), an issue's coverage state, through the issue its
-- key names (dispatch_issue_visible).
--
-- search_coverage_issues gets row security, not forced, and one policy named viewer, for all
-- commands and to public, whose USING and WITH CHECK are the same three arms: the statement does
-- not run as the request role (dispatch_request_role), or the viewer is open while no project is
-- private (the R5 fast path), or the class's predicate. Only dispatch_app meets the predicate. The
-- table's owner bypasses row security, which is not forced, so the migrations, the system pool, the
-- counting functions that run as their owner and the release before this one, which runs as the
-- owner, read and write every row as before, and every other role (the read login) passes the
-- first arm. The first two arms each read only the settings and are read once per statement. A
-- policy names no role, so it is made before dispatch_app exists (20261209203104_dispatch_app_role,
-- the last migration of this release, makes it). store.RowSecurityClasses names the table's class
-- and reason, and store.TestEveryTableIsClassedForRowSecurity holds it to the catalog.
--
-- ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes ACCESS
-- EXCLUSIVE on search_coverage_issues for the moment it runs, bounded by the runner's lock_timeout
-- and tried again as every lock wait is, and reads no row, so the census admits the migration at
-- any table size (pgmigrate's catalog-only kinds). The table has a migration of its own because
-- each of these migrations takes at most one lock of SHARE or stronger (plan v140, rd-merge
-- condition 10): the migration holds no table while it waits for another, so no request can close
-- a lock cycle with it. The counting triggers take the search coverage tables in both orders
-- inside other writes (a write of an issue refreshes its state row here and then writes a delta
-- row; a write of embeddings writes its delta rows and then refreshes the issues it names), but
-- this migration holds no other coverage table, so a writer that holds one and waits for this one
-- closes no cycle with it. No row is read, rewritten or refused, and the census answers 0.
-- Rollback is an image rollback: the release before this one runs as the owner and meets no policy.

alter table public.search_coverage_issues enable row level security;
create policy viewer on public.search_coverage_issues for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_issue_visible(search_coverage_issues.key))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_issue_visible(search_coverage_issues.key));
