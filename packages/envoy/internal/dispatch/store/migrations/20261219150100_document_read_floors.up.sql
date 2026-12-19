-- 20261219150100_document_read_floors.up.sql
--
-- One row per document whose history a content shape was introduced into (a block schema
-- element's content_versions entry): the document's artifact id, as doc_updates names it, and
-- read_version, the lowest schema version a page must read at to be served the document. Admission
-- on every process reads it (docs.PgVersioned.ReadFloor) and refuses a page below it, so a page
-- that one process refused for a shape is not admitted by a process whose room does not yet hold
-- that shape.
--
-- Its one write is an upsert that keeps the greater version (docs.PgVersioned.RaiseReadFloor and
-- RaiseReadFloorTx), so a floor never falls: one that fell when a document's last list was deleted
-- could fall after another process had added a list again, and a page below the list's version
-- would be admitted once more. It is written before the write that introduces a shape commits: by
-- the page apply check, on the rooms pool, and by a server write in the write's own transaction.
--
-- A row goes with the artifacts row it names (on delete cascade), as doc_settlements_pending's
-- does: the removal of a document clears its stored history by name and leaves this table to the
-- artifact row's own delete. The foreign key takes artifacts' SHARE ROW EXCLUSIVE lock for the
-- migration's transaction, under the runner's lock timeout.
--
-- The table is new: the release before this one neither reads nor writes it, and serves beside
-- this one while the release rolls. It holds no credential. Rolling back past it is an image
-- rollback alone.
create table document_read_floors (
    artifact_id uuid primary key references artifacts(id) on delete cascade,
    -- A block schema version, as a page's schema_version and pmdoc.SchemaVersion are, which never
    -- nears 2^31.
    -- squawk-ignore prefer-bigint-over-int
    read_version integer not null check (read_version >= 1)
);
