-- 20261218184355_rls_key_reference_excerpt_freshness.up.sql — reference_excerpt_freshness' key:
-- project_key, owner and parties, its document's.
--
-- The key trigger reference_excerpt_freshness_keys sets them on each insert, and on an update of
-- artifact_id, from the document artifact_id names (dispatch_keys_from_artifact, 20261218184331),
-- so every row written from this migration on, by this release or the one before, is keyed by its
-- own insert; store.FillKeys keys the rows stored before it. main gives the table no foreign key
-- (20261204150510), so a row can outlive its document until refs.ForgetDocument or rebuild-refs'
-- orphan sweep deletes it; the trigger alone holds its key, and a row written for a document
-- already gone, and its fill a row stored so, is keyed owner deployment with no parties.
--
-- Catalog changes alone: no column has a default, so each add writes one pg_attribute row under a
-- brief ACCESS EXCLUSIVE on the table, and the trigger takes SHARE ROW EXCLUSIVE and reads no row.
-- It rewrites and refuses no row. The release before neither reads nor writes the columns;
-- rollback is an image rollback, and the columns and the trigger stay.
alter table public.reference_excerpt_freshness add column project_key text;
alter table public.reference_excerpt_freshness add column owner text;
alter table public.reference_excerpt_freshness add column parties text[];
create trigger reference_excerpt_freshness_keys before insert or update of artifact_id on public.reference_excerpt_freshness
	for each row execute function public.dispatch_keys_from_artifact();
