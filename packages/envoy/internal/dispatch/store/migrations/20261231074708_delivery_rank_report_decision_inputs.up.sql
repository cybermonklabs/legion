-- 20261231074708_delivery_rank_report_decision_inputs.up.sql: a blocker's planned merge whose task
-- passed with no commit and no pull request holds no blocked_by wait while that pass stands
-- (store.IssueBlockerDeliveryJoin). The pass is the report's task_decision, which Dispatch writes
-- after the report row, and a failure round that fails the attempt takes it back. A write of
-- either moves the waiters' delivery rank, as a write of the report's state does (20261227025657).
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on each table, which a write of it also locks,
-- so the first statement takes both at once, and the runner tries again after a refusal.
--
-- The way back is an image rollback alone: the release before reads neither input for a blocker,
-- and a wake it does not need costs one recomputation.
set local lock_timeout = '500ms';
lock table public.workflow_run_reports, public.workflow_task_failure_rounds in share row exclusive mode nowait;

create trigger delivery_rank_report_decision_inputs after update of task_decision on public.workflow_run_reports
  for each row execute function public.delivery_rank_queue_inputs();
create trigger delivery_rank_failure_round_inputs after insert or update of failed, merged_into or delete
  on public.workflow_task_failure_rounds
  for each row execute function public.delivery_rank_queue_inputs();
