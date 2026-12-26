drop trigger check_states_owe_merge_basis on merge_window_repositories;
drop function check_states_owe_merge_basis();
alter table workflow_run_launches drop column review_base;
