-- 20261218184342_rls_key_doc_conditional_edit_queue.up.sql — doc_conditional_edit_queue's key:
-- project_key, owner and parties, its document's.
--
-- The key trigger doc_conditional_edit_queue_keys sets them on each insert, and on an update of
-- artifact_id, from the document artifact_id names (dispatch_keys_from_artifact, 20261218184331),
-- so every row written from this migration on, by this release or the one before, is keyed by its
-- own insert; store.FillKeys keys the rows stored before it. The foreign key (artifact_id,
-- project_key) to artifacts (id, subject_project) lands in flip slice 4, after its guard reads
-- artifacts' fill done: added here, it would refuse a new row under a document the fill has not
-- reached.
--
-- Catalog changes alone: no column has a default, so each add writes one pg_attribute row under a
-- brief ACCESS EXCLUSIVE on the table, and the trigger takes SHARE ROW EXCLUSIVE and reads no row.
-- It rewrites and refuses no row. The release before neither reads nor writes the columns;
-- rollback is an image rollback, and the columns and the trigger stay.
alter table public.doc_conditional_edit_queue add column project_key text;
alter table public.doc_conditional_edit_queue add column owner text;
alter table public.doc_conditional_edit_queue add column parties text[];
create trigger doc_conditional_edit_queue_keys before insert or update of artifact_id on public.doc_conditional_edit_queue
	for each row execute function public.dispatch_keys_from_artifact();
