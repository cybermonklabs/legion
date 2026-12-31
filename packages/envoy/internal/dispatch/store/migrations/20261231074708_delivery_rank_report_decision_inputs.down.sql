-- Run by hand. A rollback of the image can leave these triggers in place: the wakes they add refuse
-- no write. Run it before 20261227025657's down script, which drops the triggers' function.
drop trigger if exists delivery_rank_failure_round_inputs on public.workflow_task_failure_rounds;
drop trigger if exists delivery_rank_report_decision_inputs on public.workflow_run_reports;
