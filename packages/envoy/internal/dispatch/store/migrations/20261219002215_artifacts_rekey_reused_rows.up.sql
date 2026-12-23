-- 20261219002215_artifacts_rekey_reused_rows.up.sql — a document written with a removed one's id
-- takes the rows that id left behind.
--
-- A row of the five tables main gives no foreign key to artifacts (document_search,
-- question_document_revisions, question_version_revisions, reference_excerpt_freshness and
-- reference_excerpt_owed) can outlive its document: a removed document's question revisions stay by
-- design, since a key's revision is the sum of their weights and a key taken again keeps rising
-- from where it stood (20261203165018). Such a row keeps the removed document's key, or, written by
-- a later transaction, is keyed owner deployment (dispatch_document_owner, 20261218184331). A
-- document written with a removed one's id takes them: artifacts_rekey_reused_rows, after each
-- insert of a document, writes its key to that id's rows of the five tables that hold another, so
-- every reader sums the same revisions and
-- the census reads each row under its standing document. Only these five can hold a row of an id
-- before its document's insert, and each leads an index with artifact_id.
--
-- Its function runs as its owner (security definer, search_path pinned), so it re-keys rows the
-- writer's policy would not show, and EXECUTE is revoked from PUBLIC and granted to dispatch_app
-- (store.TestNoOwnerRunFunctionIsOpenToTheReadLogin). Each update writes key columns alone, which
-- no key trigger (`update of artifact_id`) and no audited trigger acts on.
--
-- This makes a function and a trigger. The trigger takes SHARE ROW EXCLUSIVE on artifacts, which
-- holds off writes of a document and no read, for the catalog write alone, and reads no row. It
-- rewrites and refuses no row; a document the release before writes takes its id's rows. Rollback
-- is an image rollback; the trigger stays.
create function public.dispatch_rekey_reused_rows() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  update public.document_search set project_key = new.subject_project, owner = new.owner, parties = new.parties
  where artifact_id = new.id and (project_key, owner, parties) is distinct from (new.subject_project, new.owner, new.parties);
  update public.question_document_revisions set project_key = new.subject_project, owner = new.owner, parties = new.parties
  where artifact_id = new.id and (project_key, owner, parties) is distinct from (new.subject_project, new.owner, new.parties);
  update public.question_version_revisions set project_key = new.subject_project, owner = new.owner, parties = new.parties
  where artifact_id = new.id and (project_key, owner, parties) is distinct from (new.subject_project, new.owner, new.parties);
  update public.reference_excerpt_freshness set project_key = new.subject_project, owner = new.owner, parties = new.parties
  where artifact_id = new.id and (project_key, owner, parties) is distinct from (new.subject_project, new.owner, new.parties);
  update public.reference_excerpt_owed set project_key = new.subject_project, owner = new.owner, parties = new.parties
  where artifact_id = new.id and (project_key, owner, parties) is distinct from (new.subject_project, new.owner, new.parties);
  return null;
end $$;
revoke execute on function public.dispatch_rekey_reused_rows() from public;
grant execute on function public.dispatch_rekey_reused_rows() to dispatch_app;

create trigger artifacts_rekey_reused_rows after insert on public.artifacts
	for each row execute function public.dispatch_rekey_reused_rows();
