-- 20270102140001_check_states_owe_artifacts.up.sql
--
-- A write of a document's role marks the check states of the issue whose Verification document it
-- makes or ends, before and after the change (check_states_owe_document_role).
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on artifacts alone, which stops its writes and no
-- read. The file asks for it first and waits for it at most 3 s, so a table that stays busy refuses
-- it in seconds and the runner tries again. That is why each input table has a migration of its own.
--
-- The way back is an image rollback alone: the release before settles these marks as any other.
-- The trigger fires on a change of the role alone: a fill or a propagation of the row-security keys
-- (subject_project, owner, parties and the writer and recipient columns) changes no Verification
-- document and marks nothing.
set local lock_timeout = '3s';

create trigger check_states_owe_document_role after update of role on artifacts
  for each row when (old.role is distinct from new.role)
  execute function check_states_owe_document_role();
