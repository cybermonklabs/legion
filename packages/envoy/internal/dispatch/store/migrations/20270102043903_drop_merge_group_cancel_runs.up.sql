-- Drops merge_group_cancel_runs: the workflow runs that Dispatch might have had to cancel. Dispatch no longer cancels a
-- run of GitHub's merge queue.
--
-- No view, trigger or function names the table, and no foreign key reaches it. The drop waits for its one lock for 3 s
-- at most.
--
-- No .down.sql: no release at or above the rollback floor reads or writes the table.
set local lock_timeout = '3s';

-- legion-envoy-vNEXT stopped using merge_group_cancel_runs.
-- squawk-ignore ban-drop-table
drop table public.merge_group_cancel_runs;
