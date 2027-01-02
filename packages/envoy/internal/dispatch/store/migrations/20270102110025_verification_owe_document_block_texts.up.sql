-- 20270102110025_verification_owe_document_block_texts.up.sql
--
-- A kept check text (document_block_texts, which document_block_text_store and
-- document_block_history show) that comes or changes marks owed to the verification writer the
-- issue whose Verification document holds it: the writer reads a check's text at an earlier
-- version, and the indexer writes the kept texts apart from the check's own row.
--
-- The triggers fire once for each statement and read its rows: an update marks only where a row's
-- text changed.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on document_block_texts alone, which stops its
-- writes and no read. The file asks for it first and waits for it at most 3 s, so a table that
-- stays busy refuses it in seconds and the runner tries again. That is why each input table has a
-- migration of its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_document_block_texts_insert after insert on document_block_texts
  referencing new table as next_texts
  for each statement execute function verification_owe_on_document_block_texts();
create trigger verification_owe_document_block_texts_update after update on document_block_texts
  referencing old table as previous_texts new table as next_texts
  for each statement execute function verification_owe_on_document_block_texts();
