create or replace trigger check_scope_owe_head_update after update on pull_request_heads
  for each row when ((old.repo, old.number, old.head_sha, old.state, old.issue_key, old.head_ref,
                      old.read_via, old.closed_at, old.opened_at, old.attribution_complete, old.attribution_source)
    is distinct from (new.repo, new.number, new.head_sha, new.state, new.issue_key, new.head_ref,
                      new.read_via, new.closed_at, new.opened_at, new.attribution_complete, new.attribution_source))
  execute function check_scope_owe_head();
