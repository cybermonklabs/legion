-- 20270102060011_verification_owe_events.up.sql
--
-- A test report's event (test_report.recorded) marks its issue owed to the verification writer in
-- the report's own transaction, where no check state's label moves.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on events alone, which stops its writes and no
-- read. The file asks for it first and waits for it at most 3 s, so a table that stays busy refuses
-- it in seconds and the runner tries again. That is why each input table has a migration of its
-- own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_on_test_report after insert on events
  for each row when (new.type = 'test_report.recorded')
  execute function verification_owe_test_report();
