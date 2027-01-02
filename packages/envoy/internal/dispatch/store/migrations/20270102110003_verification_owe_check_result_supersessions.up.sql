-- 20270102110003_verification_owe_check_result_supersessions.up.sql
--
-- A check result's supersession marks the issue whose check the later result records owed to the
-- verification writer where it comes, goes, or names other results.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on check_result_supersessions alone, which stops
-- its writes and no read. The file asks for it first and waits for it at most 3 s, so a table that
-- stays busy refuses it in seconds and the runner tries again. That is why each input table has a
-- migration of its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_check_result_supersessions_insert after insert on check_result_supersessions
  for each row execute function verification_owe_on_check_result_supersessions();
create trigger verification_owe_check_result_supersessions_update after update on check_result_supersessions
  for each row when ((old.later_result_id, old.earlier_result_id)
    is distinct from (new.later_result_id, new.earlier_result_id))
  execute function verification_owe_on_check_result_supersessions();
create trigger verification_owe_check_result_supersessions_delete after delete on check_result_supersessions
  for each row execute function verification_owe_on_check_result_supersessions();
