-- Drops the stored check runs of merged pull requests. No program reads them.
--
-- No .down.sql: no release at or above the rollback floor reads or writes the table.
set local lock_timeout = '3s';

-- legion-envoy-v86.0.0 stopped using ci_merged_head_runs.
-- squawk-ignore ban-drop-table
drop table public.ci_merged_head_runs;
