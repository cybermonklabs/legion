-- Drops pull_request_window_files, the changed files that the merge window read for a pull request.
-- legion-envoy-v92.0.0 (#15158) stopped reading file lists, but until #21194 (3424422048b9) the
-- statement that records a base move still read the table, and without it that statement fails,
-- so such a build records no base move. legion-envoy-v97.0.0 is the first release that holds #21194.
--
-- No .down.sql: the rollback floor is at or above legion-envoy-v97.0.0, and no release from there
-- on reads or writes the table.
--
-- The drop waits at most 3 s for its ACCESS EXCLUSIVE lock on the table, so the table's reads
-- queue behind it no longer than that.
set local lock_timeout = '3s';
-- legion-envoy-v97.0.0 stopped using pull_request_window_files.
-- squawk-ignore ban-drop-table
drop table public.pull_request_window_files;
