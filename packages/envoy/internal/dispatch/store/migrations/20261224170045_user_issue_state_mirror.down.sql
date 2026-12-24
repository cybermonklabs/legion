-- The rollback an operator runs by hand: a pin of a moved post no longer stands beside its twin.
drop trigger user_issue_state_mirror on user_issue_state;
drop function user_issue_state_mirror();
