-- 20270102110020_verification_owe_issue_role_session_holders.up.sql
--
-- A change of an issue's role holders marks each issue whose check holds a CI result that the issue
-- recorded owed to the verification writer: whether the result counts reads the holders.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on issue_role_session_holders alone, which stops
-- its writes and no read. The file asks for it first and waits for it at most 3 s, so a table that
-- stays busy refuses it in seconds and the runner tries again. That is why each input table has a
-- migration of its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_issue_role_session_holders_insert after insert on issue_role_session_holders
  referencing new table as next_holders
  for each statement execute function verification_owe_on_issue_role_session_holders();
create trigger verification_owe_issue_role_session_holders_update after update on issue_role_session_holders
  referencing old table as previous_holders new table as next_holders
  for each statement execute function verification_owe_on_issue_role_session_holders();
create trigger verification_owe_issue_role_session_holders_delete after delete on issue_role_session_holders
  referencing old table as previous_holders
  for each statement execute function verification_owe_on_issue_role_session_holders();
