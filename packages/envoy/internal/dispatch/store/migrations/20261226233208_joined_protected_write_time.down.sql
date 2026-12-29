set local lock_timeout = '500ms';

-- An image rollback runs no down file, so a release that reads these additive objects keeps them.
-- An operator runs this file only to return to the schema before 20261226233208.
drop trigger check_states_owe_merged_at on pull_request_heads;
drop function joined_approval_holds_at(timestamptz, timestamptz, timestamptz, boolean);
drop function joined_merge_time_upper_bound(timestamptz);
drop function end_joined_approval(jsonb, timestamptz, text);
alter table workflow_task_carried_heads drop column joined_approvals;
