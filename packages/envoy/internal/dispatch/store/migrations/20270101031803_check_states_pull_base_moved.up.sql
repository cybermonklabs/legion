set local lock_timeout = '500ms';

create trigger check_states_pull_base_moved
  after update of base_ref on pull_request_heads
  for each row when (old.base_ref is distinct from new.base_ref and new.state = 'open' and new.issue_key is not null)
  execute function check_states_pull_base_moved();
