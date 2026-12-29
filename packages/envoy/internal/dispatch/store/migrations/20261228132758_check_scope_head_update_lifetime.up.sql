-- check_scope_owe_head_update (20261227102834_check_scope_input_wakes) fired on an update of
-- pull_request_heads.opened_at or closed_at alone. Neither moves a pull request's scope. The
-- settler reads a former head only when it is later than its pull request's lifetime cutoff
-- (checkStateSubjects), and the write that moves the cutoff, a close or a reopen
-- (delivery.endHeadLifetime), deletes the former heads it ends; that delete marks through
-- check_scope_owe_former_head. So, as check_states_owe_head_update
-- (20261206090020_check_states_owe_pull_request_heads) does, an update of opened_at or closed_at
-- alone marks nothing.
--
-- Its own migration, so the transaction holds pull_request_heads' SHARE ROW EXCLUSIVE alone, for
-- the catalog write.
create or replace trigger check_scope_owe_head_update after update on pull_request_heads
  for each row when ((old.repo, old.number, old.head_sha, old.state, old.issue_key, old.head_ref,
                      old.read_via, old.attribution_complete, old.attribution_source)
    is distinct from (new.repo, new.number, new.head_sha, new.state, new.issue_key, new.head_ref,
                      new.read_via, new.attribution_complete, new.attribution_source))
  execute function check_scope_owe_head();
