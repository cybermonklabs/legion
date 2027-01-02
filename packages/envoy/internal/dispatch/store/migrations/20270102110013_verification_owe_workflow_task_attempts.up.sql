-- 20270102110013_verification_owe_workflow_task_attempts.up.sql
--
-- A task's attempt marks its issue owed to the verification writer where it comes, goes, or a
-- column moves: a custody write changes the task or the failure round of an attempt with no other
-- row that a trigger watches.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on workflow_task_attempts alone, which stops its
-- writes and no read. The file asks for it first and waits for it at most 3 s, so a table that
-- stays busy refuses it in seconds and the runner tries again. That is why each input table has a
-- migration of its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_workflow_task_attempts_insert after insert on workflow_task_attempts
  for each row execute function verification_owe_on_issue_row();
create trigger verification_owe_workflow_task_attempts_update after update on workflow_task_attempts
  for each row when ((old.issue_key, old.id, old.task_key, old.task_id, old.team_run, old.team_project, old.plan_id,
      old.plan_version, old.task, old.previous_attempt, old.started_at, old.fix_check, old.failure_round)
    is distinct from (new.issue_key, new.id, new.task_key, new.task_id, new.team_run, new.team_project, new.plan_id,
      new.plan_version, new.task, new.previous_attempt, new.started_at, new.fix_check, new.failure_round))
  execute function verification_owe_on_issue_row();
create trigger verification_owe_workflow_task_attempts_delete after delete on workflow_task_attempts
  for each row execute function verification_owe_on_issue_row();
