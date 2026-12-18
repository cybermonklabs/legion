-- 20261218184400_artifacts_rekey_children.up.sql — a document moved to another owner takes every
-- row it owns with it.
--
-- No route moves a document or an issue to another project, but the database admits an update of
-- issues.project_key, which artifacts_issue_project_fkey (20261218184332) cascades to each document
-- of the issue, whose key trigger then keys it by the new project. A row of the document keyed by
-- the old project after that would be a row its new project's readers cannot see and its old
-- project's readers can: the misjudgment the stored keys exist to prevent. So this trigger re-keys,
-- in the same statement, every row of the 25 tables a document owns to the document's new key,
-- block_refs' target excepted, which names another item.
--
-- It acts where a document's project_key, session_id or issue_key changes (its WHEN), the columns
-- artifacts_keys keys the document from, whether the document held a key before or not, so a row
-- the key trigger keyed under a document the fill had not reached moves too. An update of the key
-- columns alone, which the key fill makes, re-keys nothing, since the fill keys the document's rows
-- itself, table by table, and a batch that re-keyed every row of each document it keys would write
-- them all inside one batch's statement timeout. Its function runs as its owner (security definer,
-- search_path pinned), so it re-keys rows the writer's policy would not show, and EXECUTE is
-- revoked from PUBLIC and granted to dispatch_app
-- (store.TestNoOwnerRunFunctionIsOpenToTheReadLogin). It fires after artifacts_keys has keyed the
-- moved document, and each update writes key columns alone, which no key trigger (`update of
-- artifact_id`) and no audited trigger acts on.
--
-- This makes a function and a trigger. The trigger takes SHARE ROW EXCLUSIVE on artifacts, which
-- holds off writes of a document and no read, for the catalog write alone, and reads no row. It
-- rewrites and refuses no row, and the release before moves no document. Rollback is an image
-- rollback; the trigger stays.
create function public.dispatch_rekey_artifact_children() returns trigger
language plpgsql security definer set search_path = pg_catalog, public
as $$
begin
  update public.artifact_deletions set project_key = new.subject_project, owner = new.owner, parties = new.parties where artifact_id = new.id;
  update public.artifact_retirements set project_key = new.subject_project, owner = new.owner, parties = new.parties where artifact_id = new.id;
  update public.artifact_reviews set project_key = new.subject_project, owner = new.owner, parties = new.parties where artifact_id = new.id;
  update public.artifact_versions set project_key = new.subject_project, owner = new.owner, parties = new.parties where artifact_id = new.id;
  update public.block_refs set project_key = new.subject_project, owner = new.owner, parties = new.parties where artifact_id = new.id;
  update public.decision_keeps set project_key = new.subject_project, owner = new.owner, parties = new.parties where artifact_id = new.id;
  update public.doc_ask_block_authors set project_key = new.subject_project, owner = new.owner, parties = new.parties where artifact_id = new.id;
  update public.doc_checkpoints set project_key = new.subject_project, owner = new.owner, parties = new.parties where artifact_id = new.id;
  update public.doc_closed_edit_sources set project_key = new.subject_project, owner = new.owner, parties = new.parties where artifact_id = new.id;
  update public.doc_conditional_edit_queue set project_key = new.subject_project, owner = new.owner, parties = new.parties where artifact_id = new.id;
  update public.doc_pending_authors set project_key = new.subject_project, owner = new.owner, parties = new.parties where artifact_id = new.id;
  update public.doc_retired_clients set project_key = new.subject_project, owner = new.owner, parties = new.parties where artifact_id = new.id;
  update public.doc_snapshots set project_key = new.subject_project, owner = new.owner, parties = new.parties where artifact_id = new.id;
  update public.doc_updates set project_key = new.subject_project, owner = new.owner, parties = new.parties where artifact_id = new.id;
  update public.document_block_texts set project_key = new.subject_project, owner = new.owner, parties = new.parties where artifact_id = new.id;
  update public.document_block_versions set project_key = new.subject_project, owner = new.owner, parties = new.parties where artifact_id = new.id;
  update public.document_blocks set project_key = new.subject_project, owner = new.owner, parties = new.parties where artifact_id = new.id;
  update public.document_edit_notices set project_key = new.subject_project, owner = new.owner, parties = new.parties where artifact_id = new.id;
  update public.document_indexed_versions set project_key = new.subject_project, owner = new.owner, parties = new.parties where artifact_id = new.id;
  update public.document_search set project_key = new.subject_project, owner = new.owner, parties = new.parties where artifact_id = new.id;
  update public.question_document_revisions set project_key = new.subject_project, owner = new.owner, parties = new.parties where artifact_id = new.id;
  update public.question_version_revisions set project_key = new.subject_project, owner = new.owner, parties = new.parties where artifact_id = new.id;
  update public.reference_excerpt_freshness set project_key = new.subject_project, owner = new.owner, parties = new.parties where artifact_id = new.id;
  update public.reference_excerpt_owed set project_key = new.subject_project, owner = new.owner, parties = new.parties where artifact_id = new.id;
  update public.user_document_reads set project_key = new.subject_project, owner = new.owner, parties = new.parties where artifact_id = new.id;
  return null;
end $$;
revoke execute on function public.dispatch_rekey_artifact_children() from public;
grant execute on function public.dispatch_rekey_artifact_children() to dispatch_app;

create trigger artifacts_rekey_children after update of project_key, session_id, issue_key on public.artifacts
	for each row when ((old.project_key, old.session_id, old.issue_key) is distinct from (new.project_key, new.session_id, new.issue_key))
	execute function public.dispatch_rekey_artifact_children();
