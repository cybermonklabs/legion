-- Run it once no process of this release serves, after the down files of the migrations above it
-- that read head_repo or pull_request_head_repository: 20270101094310_pull_request_heads_cross_head
-- (by hand), 20270101094308_check_states_owe_fork_heads and 20270101094307_ci_repair_needs_fork_heads.
-- The trigger watches the five columns it watched before (20261206090020), in the form
-- 20261231211518_baseline holds.
drop trigger check_states_owe_head_update on pull_request_heads;
create trigger check_states_owe_head_update after update on pull_request_heads
  for each row when (((old.repo is distinct from new.repo) or (old.number is distinct from new.number)
    or (old.head_sha is distinct from new.head_sha) or (old.state is distinct from new.state)
    or (old.issue_key is distinct from new.issue_key)))
  execute function check_states_owe_head();
drop function pull_request_head_repository(text, text, text);
alter table pull_request_heads drop column head_repo, drop column head_repo_id;
