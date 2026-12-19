-- 20261219002217_rls_key_artifact_version_counts.up.sql — artifact_version_counts' key:
-- project_key, owner and parties, its document's.
--
-- The key trigger artifact_version_counts_keys sets them on each insert, and on an update of
-- artifact_id, from the document artifact_id names, so every row written from this migration on,
-- by this release or the one before, is keyed by its own insert; store.FillKeys keys the rows
-- stored before it. The row's writer is artifact_versions_version_count (20261203071000), whose
-- statement triggers fire on an insert or a delete of versions alone, so the key fill's own
-- updates of artifact_versions reach neither.
--
-- It reads the document without a lock (dispatch_keys_from_artifact_unlocked, 20261218184331), as
-- the revision tables' triggers do. The writer upserts (`insert … on conflict (artifact_id) do
-- update`), and a before-insert trigger fires before Postgres finds the conflict, so the locked
-- dispatch_keys_from_artifact would take the document's row `for key share` on every version
-- delete too: a document's removal deletes its versions before it takes the document's node
-- (api's artifactClears), and would hold the row before the node, against the store's lock order
-- (api.TestEveryObjectNodeWriterTakesTheStoreLockOrder, removeArtifact and its lensed variant).
-- The lock is not needed here: on an insert of versions, artifact_versions' own key trigger has
-- already taken that row `for key share` in the same statement, so no move of the document can
-- run between the read and the commit; on a conflict, the update keeps the row's own key and
-- drops the one the trigger read. The boot's store.FillVersionCounts inserts a document's count
-- where it has none: for a conversation file the unlocked function takes the session key shared
-- first, and for an issue's document an issue's move holds artifact_version_counts in its lock
-- list (20261218184402), the cover the revision tables have.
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
	for each row execute function public.dispatch_keys_from_artifact(); -- CONTROL: the locked function, which takes the document's row before a removal's node.
