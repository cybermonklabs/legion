-- 20270102060001_verification_owe_check_states.up.sql
--
-- A check state marks its issue owed to the verification writer, before and after any change of the
-- row.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on check_states alone, which stops its writes and
-- no read. The file asks for it first and waits for it at most 3 s, so a table that stays busy
-- refuses it in seconds and the runner tries again. That is why each input table has a migration of
-- its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_check_states_insert after insert on check_states
  for each row execute function verification_owe_on_check_states();
create trigger verification_owe_check_states_update after update on check_states
  for each row when (old.* is distinct from new.*)
  execute function verification_owe_on_check_states();
create trigger verification_owe_check_states_delete after delete on check_states
  for each row execute function verification_owe_on_check_states();
