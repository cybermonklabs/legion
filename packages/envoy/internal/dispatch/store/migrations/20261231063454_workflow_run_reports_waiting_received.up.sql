-- pgmigrate:non-transactional
-- Find the reports that still wait for a decision by when Dispatch received them, for the tester
-- wait notices (api.RunTesterWaitNotices), which read them once a minute on each worker.
create index concurrently if not exists workflow_run_reports_waiting_received
    on workflow_run_reports (received_at)
    where task_decision = 'waiting' and state in ('accepted', 'applied');
