create or replace trigger check_states_owe_head_update after update on public.pull_request_heads
  for each row when ((((old.repo is distinct from new.repo or old.number is distinct from new.number)
    or old.head_sha is distinct from new.head_sha) or old.state is distinct from new.state)
    or old.issue_key is distinct from new.issue_key)
  execute function public.check_states_owe_head();
create or replace trigger check_scope_owe_head_update after update on public.pull_request_heads
  for each row when ((old.repo, old.number, old.head_sha, old.state, old.issue_key, old.head_ref,
                      old.read_via, old.attribution_complete, old.attribution_source)
    is distinct from (new.repo, new.number, new.head_sha, new.state, new.issue_key, new.head_ref,
                      new.read_via, new.attribution_complete, new.attribution_source))
  execute function public.check_scope_owe_head();
