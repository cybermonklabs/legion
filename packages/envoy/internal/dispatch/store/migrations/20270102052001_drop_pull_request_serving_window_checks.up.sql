-- Drops the view pull_request_serving_window_checks: the checks of a pull request's commit, taken from
-- pull_request_window_checks or from pull_request_event_window_checks. Every reader now asks the second table itself.
--
-- It goes in a file of its own, before its table: pull_request_window_checks is a busy table, and a drop of it locks
-- nothing else. This drop waits for its one lock for 3 s at most.
--
-- No .down.sql: no release at or above the rollback floor reads the view.
set local lock_timeout = '3s';

-- legion-envoy-vREADERGONE stopped using pull_request_serving_window_checks.
-- squawk-ignore ban-drop-view
drop view public.pull_request_serving_window_checks;
