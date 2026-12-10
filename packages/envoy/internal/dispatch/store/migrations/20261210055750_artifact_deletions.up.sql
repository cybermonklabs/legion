-- 20261210055750_artifact_deletions.up.sql
--
-- A document of an issue or a project is deleted and restored, and its rows stay: its versions,
-- its comments, its asks, its reviews and its links are kept, and the document is marked deleted
-- with who deleted it and when (DELETE /api/v1/artifacts/{id}, POST
-- /api/v1/artifacts/{id}/restores, and their /api/v2 rows). The schema has no room for the mark
-- today: the removal of an untouched document that came before this deleted the row.
--
-- The mark is a table of its own, keyed by the document, and no column of artifacts: an added
-- column takes ACCESS EXCLUSIVE on artifacts for its catalog write, behind every long read of a
-- document and in front of every read after it, and artifacts is on the list of tables that long
-- reads hold, on which store's TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation
-- refuses that lock. search_text_versions_spec (20261202072449) keeps its marks out of
-- search_text_versions for the same reason.
--
-- artifact_deletions holds one row for each document a delete has marked at least once:
--
--   artifact_id   the document's artifacts row, whose delete takes this row with it.
--   deleted_at    when the delete marked the document, its transaction's now(); null once a
--                 restore has cleared the mark.
--   deleted_by    the actor that deleted the document, in the jsonb every other actor column of
--                 this schema holds (artifacts.created_by, comments.deleted_by); null once a
--                 restore has cleared the mark.
--   delete_count  how many times the document has been deleted.
--
-- A document is deleted while its row holds deleted_at. A document with no row has never been
-- deleted: it reads live, with a count of 0, which is how every document stored before this
-- migration reads. The delete inserts the row, or sets the mark again on the row a restore
-- cleared, and adds one to delete_count, in one statement (DELETE /api/v1/artifacts/{id} and its
-- /api/v2 row). The restore sets deleted_at and deleted_by back to null and keeps the row, so
-- delete_count survives it. A room instance records the count when its room loads, and the append
-- gate refuses an append of a room that recorded a lower count than the row holds, as it refuses
-- one to a document whose mark is set: the room was open when the delete committed, so it holds
-- whatever its browsers typed after it, which the store must not take, and the mark alone cannot
-- say so once a restore has cleared it.
--
-- artifact_deletions_deleted_together holds the two columns of the mark to one another: a
-- document is deleted with both set, and restored with neither. The table is created empty, so
-- the check is valid from its creation and no row is read to prove it.
--
-- Locks. create table writes the catalog, and its foreign key takes SHARE ROW EXCLUSIVE on
-- artifacts, which waits for the writers of artifacts that are in flight and for no read, until
-- the migration's transaction commits, bounded by the runner's lock_timeout; a writer of artifacts
-- that comes meanwhile waits for that commit. No row of artifacts is read or rewritten.
--
-- The roll. The release before this one names no artifact_deletions table: it neither reads nor
-- writes it, so it serves beside this one while the release rolls, and it reads a document this
-- release deletes as live, as it would read a column it did not name ("A deleted document" in
-- "Two builds at once", cmd/dispatch/README.md, says what it does with one). It removes the
-- artifacts row of a document nobody wrote in, which takes that document's row here with it, and
-- marks none. An image rollback leaves the table behind, and the release before does not read it.
create table artifact_deletions (
    artifact_id uuid primary key references artifacts (id) on delete cascade,
    deleted_at timestamptz,
    deleted_by jsonb,
    delete_count bigint not null default 0,
    constraint artifact_deletions_deleted_together check ((deleted_at is null) = (deleted_by is null))
);
