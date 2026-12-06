-- 20261128165631_row_security_documents.up.sql — row security on documents and the rows of a document (classes A and D of plan D4, INFRA-6168).
--
-- Class A: artifacts. An issue's document passes where its issue passes the project rule, a
-- project's document by the project rule of its project_key, and a file of an agent's conversation
-- (session_id set), which no project owns, through access.PartyClause over its one session party,
-- which holds the session to access.SessionClause and access.SessionContentClause
-- (dispatch_artifact_row_visible). Class D: every row of a document through the document it names
-- (dispatch_artifact_visible).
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

alter table public.artifacts enable row level security;
create policy viewer on public.artifacts for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_row_visible(artifacts.issue_key, artifacts.project_key, artifacts.session_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_row_visible(artifacts.issue_key, artifacts.project_key, artifacts.session_id));

alter table public.artifact_versions enable row level security;
create policy viewer on public.artifact_versions for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(artifact_versions.artifact_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(artifact_versions.artifact_id));

alter table public.doc_updates enable row level security;
create policy viewer on public.doc_updates for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(doc_updates.artifact_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(doc_updates.artifact_id));

alter table public.doc_snapshots enable row level security;
create policy viewer on public.doc_snapshots for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(doc_snapshots.artifact_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(doc_snapshots.artifact_id));

alter table public.doc_checkpoints enable row level security;
create policy viewer on public.doc_checkpoints for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(doc_checkpoints.artifact_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(doc_checkpoints.artifact_id));

alter table public.artifact_reviews enable row level security;
create policy viewer on public.artifact_reviews for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(artifact_reviews.artifact_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(artifact_reviews.artifact_id));

alter table public.doc_pending_authors enable row level security;
create policy viewer on public.doc_pending_authors for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(doc_pending_authors.artifact_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(doc_pending_authors.artifact_id));

alter table public.document_blocks enable row level security;
create policy viewer on public.document_blocks for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(document_blocks.artifact_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(document_blocks.artifact_id));

alter table public.block_refs enable row level security;
create policy viewer on public.block_refs for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(block_refs.artifact_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(block_refs.artifact_id));

alter table public.document_block_versions enable row level security;
create policy viewer on public.document_block_versions for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(document_block_versions.artifact_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(document_block_versions.artifact_id));

alter table public.document_block_texts enable row level security;
create policy viewer on public.document_block_texts for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(document_block_texts.artifact_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(document_block_texts.artifact_id));

alter table public.document_indexed_versions enable row level security;
create policy viewer on public.document_indexed_versions for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(document_indexed_versions.artifact_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(document_indexed_versions.artifact_id));

alter table public.document_edit_notices enable row level security;
create policy viewer on public.document_edit_notices for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(document_edit_notices.artifact_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(document_edit_notices.artifact_id));

alter table public.decision_keeps enable row level security;
create policy viewer on public.decision_keeps for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(decision_keeps.artifact_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(decision_keeps.artifact_id));

alter table public.doc_ask_block_authors enable row level security;
create policy viewer on public.doc_ask_block_authors for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(doc_ask_block_authors.artifact_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(doc_ask_block_authors.artifact_id));

alter table public.doc_conditional_edit_queue enable row level security;
create policy viewer on public.doc_conditional_edit_queue for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(doc_conditional_edit_queue.artifact_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(doc_conditional_edit_queue.artifact_id));

alter table public.document_search enable row level security;
create policy viewer on public.document_search for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(document_search.artifact_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(document_search.artifact_id));

alter table public.doc_closed_edit_sources enable row level security;
create policy viewer on public.doc_closed_edit_sources for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(doc_closed_edit_sources.artifact_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(doc_closed_edit_sources.artifact_id));

alter table public.user_document_reads enable row level security;
create policy viewer on public.user_document_reads for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(user_document_reads.artifact_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_artifact_visible(user_document_reads.artifact_id));
