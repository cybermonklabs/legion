-- Drops pull_request_window_check_first_reads: when Dispatch first saw each check of a pull
-- request's commit. Only the merge window's limit for a holder whose CI still runs read it, and that limit is gone.
--
-- Nothing else goes with it: no view, trigger or function names it, and no foreign key reaches it. It waits for its one
-- lock for 3 s at most.
--
-- No .down.sql: no release at or above the rollback floor reads or writes this table.
set local lock_timeout = '3s';

-- legion-envoy-vNEXT stopped using pull_request_window_check_first_reads.
-- squawk-ignore ban-drop-table
drop table public.pull_request_window_check_first_reads;
