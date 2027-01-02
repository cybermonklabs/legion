-- Drops what the merge window kept of its own approval check and of a pull request's approvals before GitHub's answer
-- decided both.
--
-- The drop changes the catalog alone and rewrites no row. Each column may go, because no release from the rollback floor
-- on reads or writes it.
--
-- No .down.sql: no release at or above the rollback floor names these columns.
set local lock_timeout = '500ms';

alter table public.pull_request_window_facts
  -- legion-envoy-v36.8.0 stopped using pull_request_window_facts.approval_history.
  -- squawk-ignore ban-drop-column
  drop column approval_history,
  -- legion-envoy-v36.8.0 stopped using pull_request_window_facts.approval_history_at.
  -- squawk-ignore ban-drop-column
  drop column approval_history_at,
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
