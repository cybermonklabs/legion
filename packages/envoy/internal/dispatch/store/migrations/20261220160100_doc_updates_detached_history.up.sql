-- 20261220160100_doc_updates_detached_history.up.sql — doc_updates admits rows detached from
-- their document: artifact_id null.
--
-- A rebuild replaces a document's whole stored history with one seed update (docs' RebuildTx).
-- Deleting the replaced rows inside the rebuild's transaction reads and deletes every TOAST chunk
-- of their bytes, which the item cap does not bound. The rebuild instead sets their artifact_id to
-- null, which writes each row's heap tuple and index entry and leaves its TOAST chunks as they are,
-- and a deleter deletes the detached rows after the commit in batches of bounded bytes
-- (deleteDetachedHistory). Every reader of a document's history, of this build and of the
-- releases before it, selects its rows by artifact_id = the document, which no null equals, so no
-- reader meets a detached row whether or not the deleter has reached it.
--
-- The primary key (artifact_id, version) forbids a null, so it goes, and doc_updates_artifact_version
-- (20261220160000), which holds the same key, becomes the table's unique constraint. The release
-- before this one reads doc_updates through an index on (artifact_id, version) and writes a row
-- with an artifact_id each time, so it reads through the new index as it read through the old and
-- no write of it fails the looser table (internal/dispatch/store/README.md, "Rolling releases").
-- The foreign key to artifacts stays: a null references nothing, so it neither checks a detached
-- row nor holds an artifact's delete back. One ALTER TABLE takes ACCESS EXCLUSIVE on doc_updates
-- once, under the runner's first-lock timeout, and reads no row: the constraint takes the built
-- index as it stands, and dropping NOT NULL checks nothing.
alter table doc_updates
    -- The same ALTER TABLE adds the unique constraint that holds the dropped key.
    -- squawk-ignore ban-drop-constraint
    drop constraint doc_updates_pkey,
    add constraint doc_updates_artifact_version unique using index doc_updates_artifact_version,
    -- Every write of every release names an artifact_id; only a rebuild's detach writes a null.
    -- squawk-ignore ban-drop-not-null
    alter column artifact_id drop not null;
