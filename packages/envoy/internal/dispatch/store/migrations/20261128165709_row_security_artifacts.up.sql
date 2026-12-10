-- 20261128165709_row_security_artifacts.up.sql — row security on artifacts (class A, store.RowSecurityDocuments).
--
-- Class A: an issue's document passes where its issue passes the project rule, a project's
-- document by the project rule of its project_key, and a file of an agent's conversation
-- (session_id set), which no project owns, through access.PartyClause over its one session party,
-- which holds the session to access.SessionClause and access.SessionContentClause
-- (dispatch_artifact_row_visible).
--
-- artifacts gets row security, not forced, and one policy named viewer, for all commands and to
-- public, whose USING and WITH CHECK are the same three arms: the statement does not run as the
-- request role (dispatch_request_role), or the viewer is open while no project is private (the R5
-- fast path), or the class's predicate. Only dispatch_app meets the predicate. The table's owner
-- bypasses row security, which is not forced, so the migrations, the system pool and the release
-- before this one, which run as the owner, read and write every row as before, and every other
-- role (the read login) passes the first arm. The first two arms each read only the settings and
-- are read once per statement. A policy names no role, so it is made before dispatch_app exists
-- (the last migration of this release makes it). store.RowSecurityClasses names the table's class
-- and reason, and store.TestEveryTableIsClassedForRowSecurity holds it to the catalog.
--
-- ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes ACCESS
-- EXCLUSIVE on artifacts for the moment it runs, bounded by the lock_timeout set below and tried
-- again as every lock wait is, and reads no row, so the census admits the migration at any table
-- size (pgmigrate's catalog-only kinds). The table has a migration of its own because each of
-- these migrations takes at most one lock of SHARE or stronger (plan v140, rd-merge condition 10):
-- the migration holds no table while it waits for another, so no request can close a lock cycle
-- with it. No row is read, rewritten or refused, and the census answers 0. Rollback is an image
-- rollback: the release before this one runs as the owner and meets no policy.

-- The smallest whole second at which one attempt at this lock was granted in at least 90% of the
-- times of each sample of the production database's locks (90.2% and 90.2%); the lock test's
-- heldTableWaits gives the samples and their waits.
set local lock_timeout = '23s';

alter table public.artifacts enable row level security;
create policy viewer on public.artifacts for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_row_visible(artifacts.issue_key, artifacts.project_key, artifacts.session_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_row_visible(artifacts.issue_key, artifacts.project_key, artifacts.session_id));
