drop trigger check_states_base_moved on merge_window_repositories;
drop function check_states_wake_pushed_branch(text, text);
drop function check_states_pull_base_moved();
drop function check_states_wake_issue(text);
drop function check_states_base_moved();
drop function check_states_wake_base_wait(bigint);
drop table check_states_issue_moves;
drop table check_states_base_waits;
