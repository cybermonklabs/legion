-- 20261229035717_check_run_completion_watermark.up.sql - check_run_verdicts keeps the last
-- completion Dispatch may have sent for each of its own check runs (INFRA-4843 t-v-record-mark,
-- spec R27), also where GitHub's answer to the update was lost. A row from before this column
-- reads its completion time from GitHub before its next conclusion update.
--
-- Adding a nullable column with no default rewrites no row, so the statement takes its ACCESS
-- EXCLUSIVE lock only for the catalog change. Both bounds make a migration that waits behind a
-- long reader or writer fail fast instead of queueing every later statement on check_run_verdicts
-- behind its lock request (INFRA-8275's lock judge). The read role reads the new column, as it reads
-- every column of the table.
set local lock_timeout = '500ms';
set local statement_timeout = '2s';

alter table check_run_verdicts add column completed_at timestamptz;
grant select (completed_at) on public.check_run_verdicts to dispatch_reader;
