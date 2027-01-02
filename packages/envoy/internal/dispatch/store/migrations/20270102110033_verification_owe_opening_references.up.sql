-- 20270102110033_verification_owe_opening_references.up.sql
--
-- An issue.updated event that records a verified opening reference marks its issue owed to the
-- verification writer: a task reads the verified reference from those events, and a retried import
-- can append that event alone. The test report events mark through the earlier event trigger
-- (20270102060011).
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on events alone, which stops its writes and no
-- read. The file asks for it first and waits for it at most 3 s, so a table that stays busy refuses
-- it in seconds and the runner tries again. That is why each input table has a migration of its
-- own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_opening_references after insert on events
  for each row when (new.type = 'issue.updated' and new.payload ? 'opening_github_reference')
  execute function verification_owe_on_issue_event();
