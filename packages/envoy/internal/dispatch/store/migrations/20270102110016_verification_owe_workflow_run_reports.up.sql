-- 20270102110016_verification_owe_workflow_run_reports.up.sql
--
-- A task run's report marks its issue owed to the verification writer where a column that a
-- decision reads moves, beside the columns of 20270102060012: its task decision, verdict, commit,
-- check serial and pull request among them.
--
-- It leaves out review_check_generation, which the check states settler advances, historical_body,
-- after_receipt, and project_key, a row-security key.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on workflow_run_reports alone, which stops its
-- writes and no read. The file asks for it first and waits for it at most 3 s, so a table that
-- stays busy refuses it in seconds and the runner tries again. That is why each input table has a
-- migration of its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_workflow_run_reports_read after update on workflow_run_reports
  for each row when ((old.id, old.seq, old.run_id, old.launch, old.summary, old.verdict, old.commit_id, old.return_to,
      old.failed_tasks, old.rating, old.rating_reason, old.handoff_id, old.reason, old.check_serial,
      old.task_decision, old.protected_test_evidence, old.pull_repository_id, old.pull_request_id,
      old.pull_identity_checked)
    is distinct from (new.id, new.seq, new.run_id, new.launch, new.summary, new.verdict, new.commit_id, new.return_to,
      new.failed_tasks, new.rating, new.rating_reason, new.handoff_id, new.reason, new.check_serial,
      new.task_decision, new.protected_test_evidence, new.pull_repository_id, new.pull_request_id,
      new.pull_identity_checked))
  execute function verification_owe_on_workflow_run_reports();
