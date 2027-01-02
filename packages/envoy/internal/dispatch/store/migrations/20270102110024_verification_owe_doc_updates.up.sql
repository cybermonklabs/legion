-- 20270102110024_verification_owe_doc_updates.up.sql
--
-- A browser edit of a document that changes its text marks owed to the verification writer the
-- issue whose Verification document it edits: the writer reads the live text of a Verification
-- document that holds no approved version. The browser write inserts the update and moves the
-- room's head in one statement, so the statement's inserted rows are all the edits.
--
-- The trigger fires once for each statement and reads the statement's rows (next_updates). Stored
-- updates do not change.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on doc_updates alone, which stops its writes and
-- no read. The file asks for it first and waits for it at most 3 s, so a table that stays busy
-- refuses it in seconds and the runner tries again. That is why each input table has a migration of
-- its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_doc_updates_insert after insert on doc_updates
  referencing new table as next_updates
  for each statement execute function verification_owe_on_doc_updates();
