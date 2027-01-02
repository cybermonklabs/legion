-- 20270102110018_verification_owe_workflow_task_slots.up.sql
--
-- A task's slot marks its issue owed to the verification writer where a column that a decision
-- reads moves, beside the columns of 20270102060014: its readiness revision, release, close, cancel
-- reason, fixed defect and archive.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on workflow_task_slots alone, which stops its
-- writes and no read. The file asks for it first and waits for it at most 3 s, so a table that
-- stays busy refuses it in seconds and the runner tries again. That is why each input table has a
-- migration of its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_workflow_task_slots_read after update on workflow_task_slots
  for each row when ((old.readiness_revision, old.release_id, old.closed_at, old.cancel_reason, old.fixes_defect, old.archive)
    is distinct from (new.readiness_revision, new.release_id, new.closed_at, new.cancel_reason, new.fixes_defect, new.archive))
  execute function verification_owe_on_workflow_task_slots();
