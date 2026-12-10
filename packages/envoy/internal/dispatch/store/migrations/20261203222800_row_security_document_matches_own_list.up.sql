-- 20261203222800_row_security_document_matches_own_list.up.sql — dispatch_document_matches admits
-- a document of a project in the viewer's own list before it calls the document rule.
--
-- dispatch_document_matches (20261129015910_search_candidates) is the owner-run candidate step of
-- every keyword read of documents: search's document arm, at the present and at a cut, the
-- related-item check, its probe of unknown words and the near-copy gate's scoring. It reads
-- document_search_vector as its owner and applies artifacts' policy itself: it answers every
-- match where its caller reads every row (dispatch_caller_reads_every_row), and otherwise each
-- match that dispatch_artifact_row_visible, the rule artifacts' policy calls, passes. That rule is
-- a security definer function, which Postgres never inlines, and for an issue's document it reads
-- the issue by key (dispatch_issue_visible) before it asks the project rule. So while a project is
-- private, a request's keyword read of documents calls the rule once for each document the words
-- match, and a word that every spec of a project holds costs a call and a read of issues for each
-- of those specs, whichever projects the viewer sees.
--
-- This replaces the function with the same signature, language, volatility, row estimate,
-- security definer and search_path, and one arm more of its OR, between those two:
-- a.project_key = any((select public.dispatch_viewer_sees())::text[]), the form
-- dispatch_issue_matches and dispatch_text_version_matches take before dispatch_sees_project. The
-- viewer's list is one init plan of the function's statement, and Postgres evaluates an OR's arms
-- in the order written, so a document of a project the viewer lists passes without the call.
--
-- The answers are the same for every viewer, since the arm admits only a document the rule admits
-- too. An artifact's project_key is written with the row and never changes (api/project_scope.go;
-- 20261109120000_embeddings_project_key), and an issue's document holds its issue's project
-- (0009_project_artifacts, 0071_agent_artifacts' artifacts_one_owner). So a project's document of
-- a listed project passes dispatch_sees_project, whose first arm is the same list, and an issue's
-- document of a listed project passes dispatch_issue_visible, whose issue is of that project. The
-- arm is no filter, and it refuses nothing:
--   - A session's document (an agent's file) has a null project_key, so the arm is null for it,
--     and the rule decides by the session's parties.
--   - A document of a project outside the viewer's list reaches the rule, which passes an open
--     viewer a public project that the list does not name (dispatch_sees_project's open arm).
-- store.TestEveryTriggerAndFunctionDeclaresHowItRunsUnderTheRequestRole holds how the function
-- runs, and api.TestTheNearCopyGatesDocumentMatchesStayNearTheFastPathWhileAProjectIsPrivate
-- holds its answers to the rule's, and its buffers in the near-copy gate's statement while a
-- project is private to four times those of the fast path.
--
-- CREATE OR REPLACE FUNCTION writes only the function's row in pg_proc and takes no table lock,
-- so the census admits the migration at any table size (pgmigrate's catalog-only kinds). It
-- neither reads, rewrites nor refuses any row, and the census answers 0. Rollback is an image
-- rollback: the function keeps its signature and its answers, and the release before row security
-- runs as the owner and meets no policy.
--
-- It names no role, so it comes before 20261209203104_dispatch_app_role.

create or replace function public.dispatch_document_matches(query tsquery, project text) returns table (artifact_id uuid)
language sql stable rows 10 security definer set search_path = pg_catalog, public
as $$
	select v.artifact_id from public.document_search v
	join public.artifacts a on a.id = v.artifact_id
	where v.search @@ $1 and ($2 = '' or a.project_key = $2)
		and ((select public.dispatch_caller_reads_every_row())
			or a.project_key = any((select public.dispatch_viewer_sees())::text[])
			or public.dispatch_artifact_row_visible(a.issue_key, a.project_key, a.session_id))
$$;
