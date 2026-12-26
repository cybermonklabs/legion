-- 20261028195714_doc_compaction_owed.up.sql
-- replaces: 20261028195714_doc_compaction_owed.up.sql sha256:276e01939b3d591692c8aaadd88bf98cda4d2d68c3f0a8009df421ded7382f52
-- INFRA-593: the documents with rows a compaction could fold, one row each, so the hourly
-- compaction sweep (docs.Service.compactionSweepPass) reads only them. Listing them from
-- doc_updates itself reads at least one entry per document every hour, by its heap or its primary
-- key. Keeping the debt in a separate table avoids adding an index or column to the potentially
-- large doc_updates log.
--
-- Every durable append (docs.PgVersioned.appendUpdateTxClass) records its document here, in the
-- statement that inserts its row, when that row is not the document's first; a document already
-- here is left as it is. A compaction that leaves no row above its fold point deletes the
-- document's row in its write's transaction, and one that leaves younger rows keeps it. A rebuild,
-- which leaves one row, and a document's deletion delete it too. Every one of those writes holds the
-- document's advisory lock, so none races another. The sweep deletes, under the same lock, a row
-- whose document holds no row after its first, as a prune leaves it; the route that removes a
-- document deletes its doc_updates rows and this row itself (api/artifact_removal.go,
-- artifactRemovalClears). No foreign key reaches artifacts: it would lock artifacts on every append
-- that records a document.
--
-- The backfill names every document holding more than one row now. It reads doc_updates (ACCESS
-- SHARE) and writes only the table it creates.
--
-- The release before this one neither reads nor writes the table. A document that only that release
-- appends to during the roll, after the backfill, is not named here; the new release's compaction
-- queue compacts it on its next append or load, and that append names it.
--
-- The migration refuses and rewrites no existing row.
-- replaces: 20261028195714_doc_compaction_owed.up.sql sha256:2187b1a40c5e13f7d67358da39fd2b62efa546f3d18b080bdfb2b4a42ef3d624
-- replaces: 20261028195714_doc_compaction_owed.up.sql sha256:8163b4f36b3bb5638b709a00de5616f687fe1aaeb1caf136059bf7db8931d918
create table doc_compaction_owed (
  artifact_id uuid primary key
);

insert into doc_compaction_owed (artifact_id)
select artifact_id from doc_updates group by artifact_id having count(*) > 1;
