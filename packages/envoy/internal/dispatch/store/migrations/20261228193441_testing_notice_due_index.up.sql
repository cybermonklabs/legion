-- pgmigrate:non-transactional
-- Let the check scheduler find waiting tester deadlines without locking report writers.
create index concurrently if not exists workflow_run_reports_testing_notice
    on workflow_run_reports (testing_notice_due_at, issue_key)
    where testing_notice_due_at is not null and task_decision = 'waiting' and state in ('accepted', 'applied');
