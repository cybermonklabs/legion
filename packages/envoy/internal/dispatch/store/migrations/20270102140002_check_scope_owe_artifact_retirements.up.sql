-- 20270102140002_check_scope_owe_artifact_retirements.up.sql
--
-- A retirement of a document, and its end, mark the check scope of the issue whose Verification
-- document it can be (check_scope_owe_document_retirement): a verification.md with no role is the
-- Verification document while no retirement holds it and no document of its issue holds the role.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on artifact_retirements alone, which stops its
-- writes and no read. The file asks for it first and waits for it at most 3 s, so a table that stays
-- busy refuses it in seconds and the runner tries again. That is why each input table has a migration
-- of its own.
--
-- The way back is an image rollback alone: the release before settles these marks as any other.
-- The trigger fires on an insert or a delete alone: an update fills or propagates the row-security
-- keys (project_key, owner, parties), which changes no Verification document and marks nothing.
set local lock_timeout = '3s';

create trigger check_scope_owe_document_retirement after insert or update or delete on artifact_retirements
  for each row execute function check_scope_owe_document_retirement();
