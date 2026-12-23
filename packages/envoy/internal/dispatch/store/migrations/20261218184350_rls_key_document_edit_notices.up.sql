-- 20261218184350_rls_key_document_edit_notices.up.sql — document_edit_notices' key: project_key,
-- owner and parties, its document's.
--
-- The key trigger document_edit_notices_keys sets them on each insert, and on an update of
-- artifact_id, from the document artifact_id names (dispatch_keys_from_artifact, 20261218184331),
-- so every row written from this migration on, by this release or the one before, is keyed by its
-- own insert; store.FillKeys keys the rows stored before it. The foreign key (artifact_id,
-- project_key) to artifacts (id, subject_project) lands in flip slice 4, after its guard reads
-- artifacts' fill done: added here, it would refuse a new row under a document the fill has not
-- reached. document_edit_notices_notify, which notifies on any update of a row with a due time,
-- is split by 20261218184358 so the fill's update of the key columns alone wakes no sweep.
--
-- Catalog changes alone: no column has a default, so each add writes one pg_attribute row under a
-- brief ACCESS EXCLUSIVE on the table, and the trigger takes SHARE ROW EXCLUSIVE and reads no row.
-- It rewrites and refuses no row. The release before neither reads nor writes the columns;
-- rollback is an image rollback, and the columns and the trigger stay.
alter table public.document_edit_notices add column project_key text;
alter table public.document_edit_notices add column owner text;
alter table public.document_edit_notices add column parties text[];
create trigger document_edit_notices_keys before insert or update of artifact_id on public.document_edit_notices
	for each row execute function public.dispatch_keys_from_artifact();
