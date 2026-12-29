-- pgmigrate:non-transactional
-- Find accepted review passes that may need another exact-head CI read.
create index concurrently if not exists workflow_run_reports_waiting_pass_issue
    on workflow_run_reports (issue_key)
    where task_decision = 'waiting' and verdict = 'pass' and state in ('accepted', 'applied');
