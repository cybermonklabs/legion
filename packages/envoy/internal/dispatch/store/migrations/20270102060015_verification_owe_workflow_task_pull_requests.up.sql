-- 20270102060015_verification_owe_workflow_task_pull_requests.up.sql
--
-- A task's pull request binding marks owed to the verification writer its issue and the issue that
-- owns the bound pull request, where it comes, goes or moves (delivery_rank_binding_inputs).
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on workflow_task_pull_requests alone, which stops
-- its writes and no read. The file asks for it first and waits for it at most 3 s, so a table that
-- stays busy refuses it in seconds and the runner tries again. That is why each input table has a
-- migration of its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_workflow_task_pull_requests_insert after insert on workflow_task_pull_requests
  for each row execute function verification_owe_on_workflow_task_pull_requests();
create trigger verification_owe_workflow_task_pull_requests_update after update on workflow_task_pull_requests
  for each row when ((old.issue_key, old.task_key, old.repo, old.number) is distinct from (new.issue_key, new.task_key, new.repo, new.number))
  execute function verification_owe_on_workflow_task_pull_requests();
create trigger verification_owe_workflow_task_pull_requests_delete after delete on workflow_task_pull_requests
  for each row execute function verification_owe_on_workflow_task_pull_requests();
