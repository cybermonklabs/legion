-- 20261218184352_rls_key_document_search.up.sql — document_search's key: project_key, owner and
-- parties, its document's.
--
-- The key trigger document_search_keys sets them on each insert, and on an update of artifact_id,
-- from the document artifact_id names (dispatch_keys_from_artifact, 20261218184331), so every row
-- written from this migration on, by this release or the one before, is keyed by its own insert;
-- store.FillKeys keys the rows stored before it. main gives document_search no foreign key to
-- artifacts (20261101182447), so a row can outlive its document; the trigger alone holds its key,
-- and a row written for a document already gone, and its fill a row stored so, is keyed owner
-- deployment with no parties, read by nobody. document_search_items_queue,
-- which queues a search item on any update, is split by 20261218184359 so the fill's update of the
-- key columns alone queues none.
--
-- Catalog changes alone: no column has a default, so each add writes one pg_attribute row under a
-- brief ACCESS EXCLUSIVE on the table, and the trigger takes SHARE ROW EXCLUSIVE and reads no row.
-- It rewrites and refuses no row. The release before neither reads nor writes the columns;
-- rollback is an image rollback, and the columns and the trigger stay.
alter table public.document_search add column project_key text;
alter table public.document_search add column owner text;
alter table public.document_search add column parties text[];
create trigger document_search_keys before insert or update of artifact_id on public.document_search
	for each row execute function public.dispatch_keys_from_artifact();
