-- 20261128165630_row_security_issues.up.sql — row security on issues (class P, store.RowSecurityProject).
--
-- Class P: a row of a table with a project column of its own belongs to that project, and passes
-- the project rule of its column: the key is one the viewer sees (read once per statement), else
-- dispatch_sees_project, which probes projects as its owner, so the policy reads no row of
-- projects under row security.
--
-- issues gets row security, not forced, and one policy named viewer, for all commands and to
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
-- EXCLUSIVE on issues for the moment it runs, bounded by the lock_timeout set below and tried
-- again as every lock wait is, and reads no row, so the census admits the migration at any table
-- size (pgmigrate's catalog-only kinds). The table has a migration of its own because each of
-- these migrations takes at most one lock of SHARE or stronger (plan v140, rd-merge condition 10):
-- the migration holds no table while it waits for another, so no request can close a lock cycle
-- with it. No row is read, rewritten or refused, and the census answers 0. Rollback is an image
-- rollback: the release before this one runs as the owner and meets no policy.

-- The smallest whole second at which one attempt at this lock was granted in at least 90% of the
-- times of each sample of the production database's locks (94.1% and 91.4%); the lock test's
-- heldTableWaits gives the samples and their waits.
set local lock_timeout = '17s';

-- issues spells the list arm as containment, (select dispatch_viewer_sees()) @> array[project_key],
-- which answers what project_key = any(...) answers for its key, never null. A plan cannot decide
-- the arms before it, init plans run at execution, so it costs this one on every row it reads: an
-- = any over an array no plan can size it costs as ten comparisons, which on issues, the table
-- every walk of the tree reads, made a generic plan probe an index for each row it walks rather
-- than hash the table once (the priorities read with a project named,
-- api.TestThePrioritiesReadKeepsItsPlansWithAProjectNamed), and the containment costs as one.
alter table public.issues enable row level security;
create policy viewer on public.issues for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or ((select dispatch_viewer_sees())::text[] @> array[issues.project_key] or dispatch_sees_project(issues.project_key)))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or ((select dispatch_viewer_sees())::text[] @> array[issues.project_key] or dispatch_sees_project(issues.project_key)));
