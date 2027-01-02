-- Drops the nine columns in which the merge window kept the run of a deployment's own approval check. The window takes
-- each approval from GitHub's review decision.
--
-- The drop changes the catalog alone and rewrites no row. It waits for the table for 3 s at most, because every save
-- of the table waits behind it.
--
-- No .down.sql: no release at or above the rollback floor, legion-envoy-v102.0.0, reads or writes these columns.
set local lock_timeout = '3s';

alter table public.pull_request_window_facts
  -- legion-envoy-v92.0.0 stopped using pull_request_window_facts.approval_check_head.
  -- squawk-ignore ban-drop-column
  drop column approval_check_head,
  -- legion-envoy-v92.0.0 stopped using pull_request_window_facts.approval_check_name.
  -- squawk-ignore ban-drop-column
  drop column approval_check_name,
  -- legion-envoy-v92.0.0 stopped using pull_request_window_facts.approval_check_run_id.
  -- squawk-ignore ban-drop-column
  drop column approval_check_run_id,
  -- legion-envoy-v92.0.0 stopped using pull_request_window_facts.approval_check_app_id.
  -- squawk-ignore ban-drop-column
  drop column approval_check_app_id,
  -- legion-envoy-v92.0.0 stopped using pull_request_window_facts.approval_check_conclusion.
  -- squawk-ignore ban-drop-column
  drop column approval_check_conclusion,
  -- legion-envoy-v92.0.0 stopped using pull_request_window_facts.approval_check_completed_at.
  -- squawk-ignore ban-drop-column
  drop column approval_check_completed_at,
  -- legion-envoy-v92.0.0 stopped using pull_request_window_facts.approval_check_answered.
  -- squawk-ignore ban-drop-column
  drop column approval_check_answered,
  -- legion-envoy-v92.0.0 stopped using pull_request_window_facts.approval_check_asked.
  -- squawk-ignore ban-drop-column
  drop column approval_check_asked,
  -- legion-envoy-v92.0.0 stopped using pull_request_window_facts.approval_check_asked_at.
  -- squawk-ignore ban-drop-column
  drop column approval_check_asked_at;
