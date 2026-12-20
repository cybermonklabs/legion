-- 20261220160000_doc_updates_artifact_version.down.sql
--
-- The rollback an operator runs by hand, outside a transaction, of a release whose build of
-- doc_updates_artifact_version failed: DROP INDEX CONCURRENTLY refuses to run inside one. It
-- applies only before 20261220160100 has made the index doc_updates' unique constraint, which then
-- owns it and refuses the drop. It takes SHARE UPDATE EXCLUSIVE on doc_updates, which no read or
-- write of the table waits on.
drop index concurrently if exists doc_updates_artifact_version;
