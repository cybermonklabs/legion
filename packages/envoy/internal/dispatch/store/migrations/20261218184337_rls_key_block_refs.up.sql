-- 20261218184337_rls_key_block_refs.up.sql — block_refs' key: project_key, owner and parties, its
-- document's, and target_project_key, the project of the item the reference names.
--
-- The key trigger block_refs_keys sets them on each insert, and on an update of artifact_id, to_kind
-- or to_id (dispatch_keys_of_block_ref, 20261218184331): the key from the document artifact_id
-- names, and the target from to_kind and to_id through dispatch_project_of_item, null for an item
-- that holds no project (a URL, a person). So every row written from this migration on, by this
-- release or the one before, is keyed by its own insert; store.FillKeys keys the rows stored before
-- it. The foreign key (artifact_id, project_key) to artifacts (id, subject_project) lands in flip
-- slice 4, after its guard reads artifacts' fill done: added here, it would refuse a new reference
-- under a document the fill has not reached.
--
-- Catalog changes alone: no column has a default, so each add writes one pg_attribute row under a
-- brief ACCESS EXCLUSIVE on the table, and the trigger takes SHARE ROW EXCLUSIVE and reads no row.
-- It rewrites and refuses no row. The release before neither reads nor writes the columns;
-- rollback is an image rollback, and the columns and the trigger stay.
alter table public.block_refs add column project_key text;
alter table public.block_refs add column owner text;
alter table public.block_refs add column parties text[];
alter table public.block_refs add column target_project_key text;
create trigger block_refs_keys before insert or update of artifact_id, to_kind, to_id on public.block_refs
	for each row execute function public.dispatch_keys_of_block_ref();
