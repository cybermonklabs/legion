-- 20270102110002_verification_owe_check_result_retractions.up.sql
--
-- A check result's retraction marks the issue whose check the result records owed to the
-- verification writer where it comes, goes, or moves to another result.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on check_result_retractions alone, which stops
-- its writes and no read. The file asks for it first and waits for it at most 3 s, so a table that
-- stays busy refuses it in seconds and the runner tries again. That is why each input table has a
-- migration of its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_check_result_retractions_insert after insert on check_result_retractions
  for each row execute function verification_owe_on_check_result_retractions();
create trigger verification_owe_check_result_retractions_update after update on check_result_retractions
  for each row when ((old.result_id)
    is distinct from (new.result_id))
  execute function verification_owe_on_check_result_retractions();
create trigger verification_owe_check_result_retractions_delete after delete on check_result_retractions
  for each row execute function verification_owe_on_check_result_retractions();
