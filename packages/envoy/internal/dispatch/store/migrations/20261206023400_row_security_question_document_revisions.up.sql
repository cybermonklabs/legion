-- 20261206023400_row_security_question_document_revisions.up.sql — row security on question_document_revisions, a kept revision of the question map (20261203165018) (class D, store.RowSecurityThroughDocument).
--
-- Class D: question_document_revisions (artifact_id) follows the document each row names, via
-- dispatch_artifact_visible, as every other row of a document (its table's own class D migration,
-- 20261128165710 to 20261128165727) and reference_excerpt_freshness (20261204150511).
--
-- Who reads and writes it. A request reads it under its viewer: the question map
-- (refs.QuestionMap, refs.QuestionMapCopies, refs.ScopeOf) reads the revision of the map's
-- document and of each document a copy is read from, beside the map, on the request store (api's
-- readSourceQuestionMap); the validator's check (refs.ReadQuestionMapRevisions) reads the
-- revisions a held tag names, on the request store (api's checkQuestionMapNotModified); and the
-- index-time resolver (refs.Reader.Questions) reads the same statements inside the transaction of
-- the write that indexes a text, a request's write under its viewer or a pass on the system pool,
-- and uses only the questions. A tag of kept revisions is sealed and checked only for a reader
-- that sees every project, whom the fast path passes every row (api's getReferenceQuestions,
-- sightBound). No statement of Go writes a row: only question_document_bump does, called by the
-- question map's trigger functions, which 20261206023403 makes run as their owner. So the policy
-- holds every request-role statement on the table to the viewer: a viewer who does not see a
-- document reads no revision of it.
--
-- question_document_revisions gets row security, not forced, and one policy named viewer, for all
-- commands and to public, whose USING and WITH CHECK are the same three arms: the statement does
-- not run as the request role (dispatch_request_role), or the viewer is open while no project is
-- private (the R5 fast path), or the class's non-inlined owner-run predicate. Only dispatch_app
-- meets the predicate. The table's owner bypasses row security, which is not forced, so the
-- migrations, the system pool, the bump and the release before this one, which run as the owner,
-- read and write every row as before, and every other role (the read login) passes the first arm.
-- A policy names no role, so it is made before dispatch_app exists (20261209203104_dispatch_app_role,
-- the last migration of this release, makes it, and its grant covers this table).
-- store.RowSecurityClasses names the table's class and reason,
-- store.TestEveryTableIsClassedForRowSecurity holds it to the catalog, and store's
-- TestARestrictedViewerReadsNoQuestionMapRevisionItDoesNotSee reads it as a viewer who does not
-- see every project.
--
-- ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes ACCESS
-- EXCLUSIVE on question_document_revisions for the moment it runs, bounded by the runner's
-- lock_timeout and tried again as every lock wait is, and reads no row, so the census admits the
-- migration at any table size (pgmigrate's catalog-only kinds). The table has a migration of its
-- own because each of these migrations takes at most one lock of SHARE or stronger (plan v140,
-- rd-merge condition 10): the migration holds no table while it waits for another, so no request
-- can close a lock cycle with it. No row is read, rewritten or refused, and the census answers 0.
-- Rollback is an image rollback: the release before this one runs as the owner and meets no policy.

alter table public.question_document_revisions enable row level security;
create policy viewer on public.question_document_revisions for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(question_document_revisions.artifact_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(question_document_revisions.artifact_id));
