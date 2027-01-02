-- 20270102130003_verification_owe_pull_request_merges.up.sql
--
-- A head row marks owed, where it comes, goes or changes, the issues whose decision reads it
-- through a merge-target chain (verification_owe_on_pull_request_merges, 20270102130001): the
-- owners of each merged pull request that landed through it, before and after. The update trigger
-- fires only where a column those chains read moves: the row's repository, number, head, base,
-- state, merge commit, issue, merge time, attribution rule and completeness, and GitHub ids.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on pull_request_heads alone, which stops its
-- writes and no read. The file asks for it first and waits for it at most 3 s, so a table that
-- stays busy refuses it in seconds and the runner tries again.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_pull_request_merges_insert after insert on pull_request_heads
  for each row execute function verification_owe_on_pull_request_merges();
create trigger verification_owe_pull_request_merges_update after update on pull_request_heads
  for each row when ((old.repo, old.number, old.head_sha, old.base_ref, old.state, old.merge_commit_sha, old.issue_key)
    is distinct from (new.repo, new.number, new.head_sha, new.base_ref, new.state, new.merge_commit_sha, new.issue_key)
    or (old.merged_at, old.attribution_rule, old.attribution_complete, old.pull_repository_id, old.pull_request_id)
    is distinct from (new.merged_at, new.attribution_rule, new.attribution_complete, new.pull_repository_id, new.pull_request_id))
  execute function verification_owe_on_pull_request_merges();
create trigger verification_owe_pull_request_merges_delete after delete on pull_request_heads
  for each row execute function verification_owe_on_pull_request_merges();
