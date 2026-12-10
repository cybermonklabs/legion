-- 20261205112600_row_security_reference_excerpt_owed.up.sql — row security on reference_excerpt_owed (class D, store.RowSecurityThroughDocument).
--
-- Class D: reference_excerpt_owed (20261205112557), the version at which a document owes every
-- mention it writes an excerpt, in one row, through the document it names (artifact_id), via
-- dispatch_artifact_visible, as reference_excerpt_freshness (20261204150511) and every other row of
-- a document (its table's own class D migration, 20261128165710 to 20261128165727). A request reads and writes it under its
-- viewer in three places: a version write's read phase reads whether the document is owed whole
-- (refs.ExcerptsMoved), the references routes' stored excerpts read it for each citing document
-- they serve (refs.StoredExcerpts, which joins that document under artifacts' policy, so it reads
-- the owed row of a document its viewer sees alone), and a document's removal deletes it
-- (refs.ForgetDocument); the writer, the reader of each served mention and the remover see the
-- document. The version write's owe (refs.OweExcerpts) and record (refs.QueueRecordExcerpts) write
-- it as the owner inside the request's transaction, as they write the document's mention rows, and
-- the excerpt reconciliation (refs.RecordExcerpts, refs.DriftedExcerptsAt, refs.NextExcerptRetry,
-- refs.NextExcerptRetryAt), the block-index pass, the forms drain, the stale-excerpt walk
-- (refs.MarkStaleExcerpts), rebuild-refs' orphan sweep and dispatch-seed read and write it on the
-- system pool, as the owner. So the policy holds every request-role read or write to the
-- document's viewer: a viewer who does not see a document reads no owed row of it.
--
-- The table gets row security, not forced, and one policy named viewer, for all commands and to
-- public, whose USING and WITH CHECK are the same three arms: the statement does not run as the
-- request role (dispatch_request_role), or the viewer is open while no project is private (the R5
-- fast path), or the class's non-inlined owner-run predicate. Only dispatch_app meets the
-- predicate. The table's owner bypasses row security, which is not forced, so the migrations, the
-- system pool and the release before this one, which run as the owner, read and write every row as
-- before, and every other role (the read login) passes the first arm. A policy names no role, so
-- it is made before dispatch_app exists (the last migration of this release makes it, and its grant
-- covers this table). store.RowSecurityClasses names each table's class and reason, and
-- store.TestEveryTableIsClassedForRowSecurity holds them to the catalog.
--
-- ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes ACCESS
-- EXCLUSIVE on its table for the moment it runs and reads no row, so the census admits the
-- migration at any table size (pgmigrate's catalog-only kinds). No row is read, rewritten or
-- refused, and the census answers 0. Rollback is an image rollback: the release before this one
-- runs as the owner and meets no policy.
--
-- It names no role, so it comes before 20261209203104_dispatch_app_role.

alter table public.reference_excerpt_owed enable row level security;
create policy viewer on public.reference_excerpt_owed for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(reference_excerpt_owed.artifact_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(reference_excerpt_owed.artifact_id));
