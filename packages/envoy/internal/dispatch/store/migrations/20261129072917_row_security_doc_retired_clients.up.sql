-- 20261129072917_row_security_doc_retired_clients.up.sql — row security on doc_retired_clients (class D, store.RowSecurityThroughDocument).
--
-- Class D: doc_retired_clients (20261128234500), the clients of a document's history that a
-- rebuild replaced, through the document it names (artifact_id), via dispatch_artifact_visible,
-- as every other row of a document (its table's own class D migration, 20261128165710 to
-- 20261128165727). The document service
-- writes and reads it as the owner (docs.rebuildUpload, docs.readRetiredClients), so the policy
-- holds any request-role read or write to the document's viewer.
--
-- The table gets row security, not forced, and one policy named viewer, for all commands and to
-- public, whose USING and WITH CHECK are the same three arms: the statement does not run as the
-- request role (dispatch_request_role), or the viewer is open while no project is private (the R5
-- fast path), or the class's non-inlined owner-run predicate. Only dispatch_app meets the
-- predicate. The table's owner bypasses row security, which is not forced, so the migrations, the
-- system pool and the release before this one, which run as the owner, read and write every row as
-- before, and every other role (the read login) passes the first arm. A policy names no role, so
-- it is made before dispatch_app exists (the last migration of this release makes it).
-- store.RowSecurityClasses names each table's class and reason, and
-- store.TestEveryTableIsClassedForRowSecurity holds them to the catalog.
--
-- ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes ACCESS
-- EXCLUSIVE on its table for the moment it runs and reads no row, so the census admits the
-- migration at any table size (pgmigrate's catalog-only kinds). No row is read, rewritten or
-- refused, and the census answers 0. Rollback is an image rollback: the release before this one
-- runs as the owner and meets no policy.

alter table public.doc_retired_clients enable row level security;
create policy viewer on public.doc_retired_clients for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(doc_retired_clients.artifact_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(doc_retired_clients.artifact_id));
