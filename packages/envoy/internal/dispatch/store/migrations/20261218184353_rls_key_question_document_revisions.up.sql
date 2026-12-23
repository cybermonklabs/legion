-- 20261218184353_rls_key_question_document_revisions.up.sql — question_document_revisions' key:
-- project_key, owner and parties, its document's.
--
-- The key trigger question_document_revisions_keys sets them on each insert, and on an update of
-- artifact_id, from the document artifact_id names (dispatch_keys_from_artifact_unlocked,
-- 20261218184331, which says why it takes no lock), so every row a bump writes from this migration
-- on (question_document_bump, of this release or the one before) is keyed by its own insert;
-- store.FillKeys keys the rows stored before it. main gives the table no foreign key
-- (20261203165018), so a revision can outlive its document; the trigger alone holds its key, and a
-- row a later transaction writes for a document already gone, as a bump that folds a removed
-- document's revisions does, and its fill a row stored so, is
-- keyed owner deployment with no parties. A bump folds a key's rows with
-- `for update skip locked`, so a fill batch that holds some of them makes it fold fewer, and no
-- row's weight is lost.
--
-- Catalog changes alone: no column has a default, so each add writes one pg_attribute row under a
-- brief ACCESS EXCLUSIVE on the table, and the trigger takes SHARE ROW EXCLUSIVE and reads no row.
-- It rewrites and refuses no row. The release before neither reads nor writes the columns;
-- rollback is an image rollback, and the columns and the trigger stay.
alter table public.question_document_revisions add column project_key text;
alter table public.question_document_revisions add column owner text;
alter table public.question_document_revisions add column parties text[];
create trigger question_document_revisions_keys before insert or update of artifact_id on public.question_document_revisions
	for each row execute function public.dispatch_keys_from_artifact_unlocked();
