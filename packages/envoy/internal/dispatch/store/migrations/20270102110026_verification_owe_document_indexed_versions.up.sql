-- 20270102110026_verification_owe_document_indexed_versions.up.sql
--
-- A version of a Verification document recorded as indexed marks owed to the verification writer
-- the issue of the document: the writer recovers the checks' text of a version that holds no index
-- from the stored version, and the indexer records the version apart from the check's own row.
--
-- The trigger fires once for each statement and reads the statement's rows (next_versions).
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on document_indexed_versions alone, which stops
-- its writes and no read. The file asks for it first and waits for it at most 3 s, so a table that
-- stays busy refuses it in seconds and the runner tries again. That is why each input table has a
-- migration of its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_document_indexed_versions_insert after insert on document_indexed_versions
  referencing new table as next_versions
  for each statement execute function verification_owe_on_document_indexed_versions();
