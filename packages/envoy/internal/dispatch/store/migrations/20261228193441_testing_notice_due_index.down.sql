-- pgmigrate:non-transactional
-- Remove the scheduler's index before dropping the tester basis columns.
drop index concurrently if exists workflow_run_reports_testing_notice;
