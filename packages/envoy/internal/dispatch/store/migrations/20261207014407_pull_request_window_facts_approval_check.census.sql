-- 20261207014407 adds nine nullable columns to pull_request_window_facts, approval_check_head,
-- approval_check_name, approval_check_run_id, approval_check_app_id, approval_check_conclusion,
-- approval_check_completed_at, approval_check_answered, approval_check_asked and
-- approval_check_asked_at, with no default and no check, and fills them nowhere: every existing
-- row holds null, so it refuses no row and rewrites none.
select 0;
