drop trigger workflow_review_checks_notify on ci_head_evidence;
drop function workflow_review_checks_notify();
drop view workflow_review_checks_owed;
alter table workflow_run_reports drop column review_check_generation;
