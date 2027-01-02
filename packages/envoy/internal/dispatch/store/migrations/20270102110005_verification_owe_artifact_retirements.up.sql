-- 20270102110005_verification_owe_artifact_retirements.up.sql
--
-- A document's retirement marks the issue whose Verification document it is owed to the
-- verification writer where it comes, goes or moves to another document: a retired document at the
-- slug verification-md plays no role.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on artifact_retirements alone, which stops its
-- writes and no read. The file asks for it first and waits for it at most 3 s, so a table that
-- stays busy refuses it in seconds and the runner tries again. That is why each input table has a
-- migration of its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_artifact_retirements_insert after insert on artifact_retirements
  for each row execute function verification_owe_on_verification_document();
create trigger verification_owe_artifact_retirements_update after update on artifact_retirements
  for each row when (old.artifact_id is distinct from new.artifact_id)
  execute function verification_owe_on_verification_document();
create trigger verification_owe_artifact_retirements_delete after delete on artifact_retirements
  for each row execute function verification_owe_on_verification_document();
