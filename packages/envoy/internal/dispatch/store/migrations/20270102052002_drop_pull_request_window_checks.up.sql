-- Drops pull_request_window_checks: how the checks of a pull request's commit stood, as Envoy's listener reported them.
-- The merge window takes them from pull_request_event_window_checks, which Dispatch makes from its own CI record.
--
-- The table takes its six triggers with it. Of their functions only pull_request_window_checks_cause goes:
-- pull_request_event_window_checks uses pull_request_window_checks_version and its sequence, and other tables use
-- merge_window_notify. The drop waits for its one lock for 3 s at most.
--
-- No .down.sql: no release at or above the rollback floor reads or writes the table.
set local lock_timeout = '3s';

-- legion-envoy-vREADERGONE stopped using pull_request_window_checks.
-- squawk-ignore ban-drop-table
drop table public.pull_request_window_checks;

-- squawk-ignore ban-drop-function
drop function public.pull_request_window_checks_cause();
