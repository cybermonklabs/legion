-- 20270102110012_verification_owe_check_state_pull_scope_owed.up.sql
--
-- An issue's check-scope mark marks the issue owed to the verification writer where it comes or
-- goes, while the issue holds a set of check states: a decision reads whether one stands.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on check_state_pull_scope_owed alone, which stops
-- its writes and no read. The file asks for it first and waits for it at most 3 s, so a table that
-- stays busy refuses it in seconds and the runner tries again. That is why each input table has a
-- migration of its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_check_state_pull_scope_owed_insert after insert on check_state_pull_scope_owed
  for each row execute function verification_owe_on_check_state_marks();
create trigger verification_owe_check_state_pull_scope_owed_update after update on check_state_pull_scope_owed
  for each row when ((old.issue_key)
    is distinct from (new.issue_key))
  execute function verification_owe_on_check_state_marks();
create trigger verification_owe_check_state_pull_scope_owed_delete after delete on check_state_pull_scope_owed
  for each row execute function verification_owe_on_check_state_marks();
