-- 20270102060009_verification_owe_workflow_task_readiness_base_tips.up.sql
--
-- A branch's newest pushed tip marks owed to the verification writer the issues of the open pull
-- requests whose base is that branch, where the tip comes, moves or goes.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on workflow_task_readiness_base_tips alone, which
-- stops its writes and no read. The file asks for it first and waits for it at most 3 s, so a table
-- that stays busy refuses it in seconds and the runner tries again. That is why each input table
-- has a migration of its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_workflow_task_readiness_base_tips_insert after insert on workflow_task_readiness_base_tips
  for each row execute function verification_owe_on_workflow_task_readiness_base_tips();
create trigger verification_owe_workflow_task_readiness_base_tips_update after update on workflow_task_readiness_base_tips
  for each row when ((old.repo, old.base_ref, old.sha) is distinct from (new.repo, new.base_ref, new.sha))
  execute function verification_owe_on_workflow_task_readiness_base_tips();
create trigger verification_owe_workflow_task_readiness_base_tips_delete after delete on workflow_task_readiness_base_tips
  for each row execute function verification_owe_on_workflow_task_readiness_base_tips();
