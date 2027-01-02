-- 20270102110034_verification_owe_finalized_outcomes.up.sql
--
-- A pull_request.finalized outcome marks owed to the verification writer its issue and each issue
-- that waits on that issue's delivery: a task's inputs stand only while the newest outcome of the
-- merge judges it protected (workflowstore's protectedTaskFinalization), so a correction that takes
-- the credit back changes which reports the merge gate counts for the waiting issues.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on events alone, which stops its writes and no
-- read. The file asks for it first and waits for it at most 3 s, so a table that stays busy refuses
-- it in seconds and the runner tries again. That is why each input table has a migration of its
-- own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_events_finalized after insert on events
  for each row when (new.type = 'pull_request.finalized')
  execute function verification_owe_on_finalized_event();
