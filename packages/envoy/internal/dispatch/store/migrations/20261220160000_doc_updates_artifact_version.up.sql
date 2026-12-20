-- pgmigrate:non-transactional
-- 20261220160000_doc_updates_artifact_version.up.sql — the unique index that takes over from
-- doc_updates' primary key in 20261220160100_doc_updates_detached_history.
--
-- doc_updates_artifact_version on doc_updates (artifact_id, version) holds the key the primary
-- key holds, and 20261220160100 makes it the table's unique constraint once the primary key goes,
-- so a rebuild can detach the history it replaces from its document (artifact_id null) and leave
-- the delete of that history's bytes to batches after its commit (docs' RebuildTx,
-- deleteDetachedHistory). A unique constraint, unlike a primary key, admits null in its columns,
-- and every null is distinct from every other, so detached rows of any number of documents and
-- versions stand under it.
--
-- It is built `concurrently`, outside the runner's transaction, because doc_updates takes a row at
-- every append of a document (store/README.md, "An index on a large table can be built
-- concurrently"): a plain build holds SHARE on it for one read of the table, which holds every
-- append until it ends. A failed build leaves an INVALID index of this name, which the runner
-- drops with DROP INDEX CONCURRENTLY and builds again on its next attempt or boot.
create unique index concurrently if not exists doc_updates_artifact_version
    on doc_updates (artifact_id, version);
