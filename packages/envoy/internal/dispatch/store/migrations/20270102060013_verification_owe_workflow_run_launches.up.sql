-- 20270102060013_verification_owe_workflow_run_launches.up.sql
--
-- A task run's launch marks its issue owed to the verification writer where it comes, goes, or its
-- placement moves, as it moves the delivery ranks (delivery_rank_launch_inputs).
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on workflow_run_launches alone, which stops its
-- writes and no read. The file asks for it first and waits for it at most 3 s, so a table that
-- stays busy refuses it in seconds and the runner tries again. That is why each input table has a
-- migration of its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_workflow_run_launches_insert after insert on workflow_run_launches
  for each row execute function verification_owe_on_workflow_run_launches();
create trigger verification_owe_workflow_run_launches_update after update on workflow_run_launches
  for each row when ((old.issue_key, old.placement) is distinct from (new.issue_key, new.placement))
  execute function verification_owe_on_workflow_run_launches();
create trigger verification_owe_workflow_run_launches_delete after delete on workflow_run_launches
  for each row execute function verification_owe_on_workflow_run_launches();
