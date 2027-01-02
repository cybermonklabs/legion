-- 20270102060014_verification_owe_workflow_task_slots.up.sql
--
-- A task's slot marks its issue owed to the verification writer where it comes, goes, or a column
-- that moves the delivery ranks moves (delivery_rank_plan_inputs).
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on workflow_task_slots alone, which stops its
-- writes and no read. The file asks for it first and waits for it at most 3 s, so a table that
-- stays busy refuses it in seconds and the runner tries again. That is why each input table has a
-- migration of its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_workflow_task_slots_insert after insert on workflow_task_slots
  for each row execute function verification_owe_on_workflow_task_slots();
create trigger verification_owe_workflow_task_slots_update after update on workflow_task_slots
  for each row when ((old.issue_key, old.task_key, old.task_id, old.merges, old.cancelled, old.attempt, old.result_attempt)
    is distinct from (new.issue_key, new.task_key, new.task_id, new.merges, new.cancelled, new.attempt, new.result_attempt))
  execute function verification_owe_on_workflow_task_slots();
create trigger verification_owe_workflow_task_slots_delete after delete on workflow_task_slots
  for each row execute function verification_owe_on_workflow_task_slots();
