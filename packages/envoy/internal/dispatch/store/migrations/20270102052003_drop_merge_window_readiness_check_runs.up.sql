-- Drops merge_window_readiness_check_runs: the newest report of each check run on a commit, by which the merge window
-- refused an older answer of GitHub. The merge window now takes its checks from Dispatch's CI record, where
-- ci_check_runs keeps the newest report of each check run.
--
-- No view, trigger or function names the table, and no foreign key reaches it. The drop waits for its one lock for 3 s
-- at most.
--
-- No .down.sql: no release at or above the rollback floor reads or writes the table.
set local lock_timeout = '3s';

-- legion-envoy-vREADERGONE stopped using merge_window_readiness_check_runs.
-- squawk-ignore ban-drop-table
drop table public.merge_window_readiness_check_runs;
