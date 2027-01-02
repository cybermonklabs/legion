-- Drops merge_window_current_file_lists, the view of the saved file lists that no base move has
-- made stale. legion-envoy-v92.0.0 (#15158) stopped reading file lists, and no release from
-- legion-envoy-v97.0.0, the first release that holds #21194 (3424422048b9), reads the view. The
-- next migration drops pull_request_window_files, the table under it.
--
-- No .down.sql: the rollback floor is at or above legion-envoy-v97.0.0, and no release from there
-- on reads the view.
--
-- The drop waits at most 3 s for its ACCESS EXCLUSIVE lock on the view, so the view's reads queue
-- behind it no longer than that.
set local lock_timeout = '3s';
-- legion-envoy-v97.0.0 stopped using merge_window_current_file_lists.
-- squawk-ignore ban-drop-view
drop view public.merge_window_current_file_lists;
