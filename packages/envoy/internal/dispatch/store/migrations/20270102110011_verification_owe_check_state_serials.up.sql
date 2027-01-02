-- 20270102110011_verification_owe_check_state_serials.up.sql
--
-- An issue's check-state serials and owed bases mark the issue owed to the verification writer
-- where they come, go or move, while the issue holds a set of check states: a decision reads
-- whether its check states are current.
--
-- The update trigger leaves out project_key, a row-security key: its fill changes no decision.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on check_state_serials alone, which stops its
-- writes and no read. The file asks for it first and waits for it at most 3 s, so a table that
-- stays busy refuses it in seconds and the runner tries again. That is why each input table has a
-- migration of its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_check_state_serials_insert after insert on check_state_serials
  for each row execute function verification_owe_on_check_state_marks();
create trigger verification_owe_check_state_serials_update after update on check_state_serials
  for each row when ((old.issue_key, old.serial, old.verification_serial, old.basis_owed, old.parent_verification_owed)
    is distinct from (new.issue_key, new.serial, new.verification_serial, new.basis_owed, new.parent_verification_owed))
  execute function verification_owe_on_check_state_marks();
create trigger verification_owe_check_state_serials_delete after delete on check_state_serials
  for each row execute function verification_owe_on_check_state_marks();
