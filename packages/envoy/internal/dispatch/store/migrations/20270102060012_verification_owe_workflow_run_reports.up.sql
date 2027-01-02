-- 20270102060012_verification_owe_workflow_run_reports.up.sql
--
-- A task run's report marks its issue owed to the verification writer where it comes, goes, or its
-- state or result pull request moves, the columns that move the delivery ranks
-- (delivery_rank_report_inputs).
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on workflow_run_reports alone, which stops its
-- writes and no read. The file asks for it first and waits for it at most 3 s, so a table that
-- stays busy refuses it in seconds and the runner tries again. That is why each input table has a
-- migration of its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_workflow_run_reports_insert after insert on workflow_run_reports
  for each row execute function verification_owe_on_workflow_run_reports();
create trigger verification_owe_workflow_run_reports_update after update on workflow_run_reports
  for each row when ((old.issue_key, old.state, old.result_pull_request) is distinct from (new.issue_key, new.state, new.result_pull_request))
  execute function verification_owe_on_workflow_run_reports();
create trigger verification_owe_workflow_run_reports_delete after delete on workflow_run_reports
  for each row execute function verification_owe_on_workflow_run_reports();
