create or replace trigger check_states_owe_head_update after update on public.pull_request_heads
  for each row when ((old.repo, old.number, old.head_sha, old.state, old.issue_key)
    is distinct from (new.repo, new.number, new.head_sha, new.state, new.issue_key))
  execute function public.check_states_owe_head();
create or replace trigger check_scope_owe_head_update after update on public.pull_request_heads
  for each row when ((old.repo, old.number, old.head_sha, old.state, old.issue_key, old.head_ref,
                      old.read_via, old.attribution_complete, old.attribution_source)
    is distinct from (new.repo, new.number, new.head_sha, new.state, new.issue_key, new.head_ref,
                      new.read_via, new.attribution_complete, new.attribution_source))
  execute function public.check_scope_owe_head();
