-- 20261218184360_rls_key_artifact_version_counts.up.sql — artifact_version_counts' key:
-- project_key, owner and parties, its document's.
--
-- main added the table (20261203071000), one row a document, after this slice's list of the tables
-- a document owns was written, so it is keyed here as the others are, and the count is 28.
--
-- The key trigger artifact_version_counts_keys sets them on each insert, and on an update of
-- artifact_id, from the document artifact_id names (dispatch_keys_from_artifact, 20261218184331),
-- so every row written from this migration on, by this release or the one before, is keyed by its
-- own insert; store.FillKeys keys the rows stored before it. The row's writer is
-- artifact_versions_version_count (20261203071001), whose statement triggers fire on an insert or
-- a delete of versions alone, so the key fill's own updates of artifact_versions reach neither.
-- The foreign key (artifact_id, project_key) to artifacts (id, subject_project) lands in flip
-- slice 4, after its guard reads artifacts' fill done: added here, it would refuse a first version
-- of a document the fill has not reached.
--
-- Catalog changes alone: no column has a default, so each add writes one pg_attribute row under a
-- brief ACCESS EXCLUSIVE on the table, and the trigger takes SHARE ROW EXCLUSIVE and reads no row.
-- It rewrites and refuses no row. The release before neither reads nor writes the columns;
-- rollback is an image rollback, and the columns and the trigger stay.
alter table public.artifact_version_counts add column project_key text;
alter table public.artifact_version_counts add column owner text;
alter table public.artifact_version_counts add column parties text[];
create trigger artifact_version_counts_keys before insert or update of artifact_id on public.artifact_version_counts
	for each row execute function public.dispatch_keys_from_artifact();
