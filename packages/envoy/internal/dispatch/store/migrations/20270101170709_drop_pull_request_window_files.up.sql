-- Drops pull_request_window_files, the changed files that the merge window read for a pull request,
-- and merge_window_current_file_lists, the view over it. legion-envoy-v92.0.0 (#15158) stopped
-- reading file lists, but until #21194 (3424422048b9) the statement that records a base move still
-- read the table, and without it that statement fails, so such a build records no base move.
--
-- No .down.sql: the rollback floor is the first release that holds #21194, and no release from
-- there on reads or writes the table or the view.
--
-- Both are locked at once or not at all, so that no read waits for one while this holds the other.
set local lock_timeout = '3s';
lock table public.pull_request_window_files, public.merge_window_current_file_lists in access exclusive mode nowait;
drop view public.merge_window_current_file_lists;
-- The first legion-envoy release that holds #21194 (3424422048b9) stopped using pull_request_window_files.
-- squawk-ignore ban-drop-table
drop table public.pull_request_window_files;
