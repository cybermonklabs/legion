-- 20270102110014_verification_owe_workflow_task_failure_rounds.up.sql
--
-- A task's failure round marks its issue owed to the verification writer where it comes, goes, or a
-- column moves: the check settlement writes a round with no other row that a trigger watches.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on workflow_task_failure_rounds alone, which
-- stops its writes and no read. The file asks for it first and waits for it at most 3 s, so a table
-- that stays busy refuses it in seconds and the runner tries again. That is why each input table
-- has a migration of its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_workflow_task_failure_rounds_insert after insert on workflow_task_failure_rounds
  for each row execute function verification_owe_on_issue_row();
create trigger verification_owe_workflow_task_failure_rounds_update after update on workflow_task_failure_rounds
  for each row when ((old.issue_key, old.id, old.inputs, old.members, old.failed, old.reports, old.released, old.finished_at,
      old.merged_into)
    is distinct from (new.issue_key, new.id, new.inputs, new.members, new.failed, new.reports, new.released, new.finished_at,
      new.merged_into))
  execute function verification_owe_on_issue_row();
create trigger verification_owe_workflow_task_failure_rounds_delete after delete on workflow_task_failure_rounds
  for each row execute function verification_owe_on_issue_row();
