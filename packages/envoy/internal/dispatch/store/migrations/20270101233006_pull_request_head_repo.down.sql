-- Run it once no process of this release serves, after the down files of the migrations above it
-- that read head_repo or pull_request_head_repository: 20270101233010_pull_request_heads_cross_head
-- (by hand), 20270101233009_pull_request_head_in_repo_head_repository,
-- 20270101233008_check_states_owe_fork_heads and 20270101233007_ci_repair_needs_fork_heads.
-- The trigger watches the five columns it watched before, written as 20261206090020 wrote it: Postgres
-- keeps the row comparison as the nested ORs that 20261231211518_baseline holds.
drop trigger check_states_owe_head_update on pull_request_heads;
create trigger check_states_owe_head_update after update on pull_request_heads
  for each row when ((old.repo, old.number, old.head_sha, old.state, old.issue_key)
    is distinct from (new.repo, new.number, new.head_sha, new.state, new.issue_key))
  execute function check_states_owe_head();
drop function pull_request_head_repository(text, text, text);
alter table pull_request_heads drop column head_repo, drop column head_repo_id;
