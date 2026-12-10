-- 20261128165651_row_security_going_requests.up.sql — row security on going_requests (class P, store.RowSecurityProject).
--
-- Class P: a row of a table with a project column of its own belongs to that project, and passes
-- the project rule of its column: the key is one the viewer sees (read once per statement), else
-- dispatch_sees_project, which probes projects as its owner, so the policy reads no row of
-- projects under row security.
--
-- going_requests gets row security, not forced, and one policy named viewer, for all commands and
-- to public, whose USING and WITH CHECK are the same three arms: the statement does not run as the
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
-- EXCLUSIVE on going_requests for the moment it runs, bounded by the runner's lock_timeout and
-- tried again as every lock wait is, and reads no row, so the census admits the migration at any
-- table size (pgmigrate's catalog-only kinds). The table has a migration of its own because each
-- of these migrations takes at most one lock of SHARE or stronger (plan v140, rd-merge condition
-- 10): the migration holds no table while it waits for another, so no request can close a lock
-- cycle with it. No row is read, rewritten or refused, and the census answers 0. Rollback is an
-- image rollback: the release before this one runs as the owner and meets no policy.

-- going_requests' predicate is dispatch_going_request_visible: every non-empty project key
-- passes the project rule, so a missing key and a hidden project both fail. Only a question
-- about every project ('') passes by its own author, the viewer's caller
-- (dispatch.viewer_credential) compared as model.Actor.SameCredential compares it.
alter table public.going_requests enable row level security;
create policy viewer on public.going_requests for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_going_request_visible(going_requests.project, going_requests.author))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_going_request_visible(going_requests.project, going_requests.author));
