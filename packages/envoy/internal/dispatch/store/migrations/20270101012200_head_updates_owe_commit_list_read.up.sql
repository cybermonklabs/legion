-- A pull request that a commit message credits answers its issue's checks as unknown while its
-- commit list was cut (pull_request_heads.commit_list_read), so a change of that answer, and of the
-- source beside it, moves the settled state of the issue's checks. check_states_owe_head_update now
-- marks for both, and check_scope_owe_head_update, which marks for the source already, for the
-- answer.
--
-- Its own migration, so the transaction holds pull_request_heads' SHARE ROW EXCLUSIVE alone, for
-- the catalog writes.
set local lock_timeout = '3s';
create or replace trigger check_states_owe_head_update after update on public.pull_request_heads
  for each row when ((old.repo, old.number, old.head_sha, old.state, old.issue_key,
                      old.attribution_source, old.commit_list_read)
    is distinct from (new.repo, new.number, new.head_sha, new.state, new.issue_key,
                      new.attribution_source, new.commit_list_read))
  execute function public.check_states_owe_head();
create or replace trigger check_scope_owe_head_update after update on public.pull_request_heads
  for each row when ((old.repo, old.number, old.head_sha, old.state, old.issue_key, old.head_ref,
                      old.read_via, old.attribution_complete, old.attribution_source, old.commit_list_read)
    is distinct from (new.repo, new.number, new.head_sha, new.state, new.issue_key, new.head_ref,
                      new.read_via, new.attribution_complete, new.attribution_source, new.commit_list_read))
  execute function public.check_scope_owe_head();
