-- 20261128165755_row_security_refs.up.sql — row security on refs (class R, store.RowSecurityReferences).
--
-- Class R: a reference goes through its from item and its to item, judged by dispatch_ref_visible
-- (an issue by key, a document by id on the from side and by ref_key on the to side, an ask, a
-- comment and a message by id, a document's block by node id, a component by its project, an
-- item's block by its item, and a kind that holds no project passes an open viewer). A request
-- writes the references its own text derives as the owner, inside its transaction
-- (store.QueueAsOwner), so a citation of a key nobody holds or of an object the writer does not
-- see is written and removed as on main, and this policy judges what it reads.
--
-- refs gets row security, not forced, and one policy named viewer, for all commands and to public,
-- whose USING and WITH CHECK are the same three arms: the statement does not run as the request
-- role (dispatch_request_role), or the viewer is open while no project is private (the R5 fast
-- path), or the class's predicate. Only dispatch_app meets the predicate. The table's owner
-- bypasses row security, which is not forced, so the migrations, the system pool and the release
-- before this one, which run as the owner, read and write every row as before, and every other
-- role (the read login) passes the first arm. The first two arms each read only the settings and
-- are read once per statement. A policy names no role, so it is made before dispatch_app exists
-- (the last migration of this release makes it). store.RowSecurityClasses names the table's class
-- and reason, and store.TestEveryTableIsClassedForRowSecurity holds it to the catalog.
--
-- ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes ACCESS
-- EXCLUSIVE on refs for the moment it runs, bounded by the lock_timeout set below and tried again
-- as every lock wait is, and reads no row, so the census admits the migration at any table size
-- (pgmigrate's catalog-only kinds). The table has a migration of its own because each of these
-- migrations takes at most one lock of SHARE or stronger (plan v140, rd-merge condition 10): the
-- migration holds no table while it waits for another, so no request can close a lock cycle with
-- it. No row is read, rewritten or refused, and the census answers 0. Rollback is an image
-- rollback: the release before this one runs as the owner and meets no policy.

-- The smallest whole second at which one attempt at this lock was granted in at least 90% of the
-- times of each sample of the production database's locks (94.1% and 97.1%); the lock test's
-- heldTableWaits gives the samples and their waits.
set local lock_timeout = '16s';

alter table public.refs enable row level security;
create policy viewer on public.refs for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_ref_visible(refs.from_kind, refs.from_id, refs.to_kind, refs.to_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_ref_visible(refs.from_kind, refs.from_id, refs.to_kind, refs.to_id));
