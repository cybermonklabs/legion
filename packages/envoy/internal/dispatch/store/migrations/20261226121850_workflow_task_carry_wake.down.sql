drop trigger check_states_owe_merge_basis on merge_window_repositories;
drop function check_states_owe_merge_basis();
drop trigger check_states_owe_merged_at on pull_request_heads;
alter table workflow_run_launches drop column review_base;
alter table workflow_task_carried_heads drop column joined_scopes, drop column joined_approvals,
  drop column joined_withdrawn, drop column landed_sha;
drop function end_joined_approval(jsonb, timestamptz, text);
drop function joined_approval_holds_at(timestamptz, timestamptz, timestamptz, boolean);
drop function joined_merge_time_upper_bound(timestamptz);
