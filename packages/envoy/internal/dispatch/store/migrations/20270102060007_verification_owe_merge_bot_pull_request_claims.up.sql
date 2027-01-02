-- 20270102060007_verification_owe_merge_bot_pull_request_claims.up.sql
--
-- A merge-bot claim marks its pull request's issue owed to the verification writer where
-- pull_request_head_in_repo's answer changes with the head unchanged, and the pull requests stacked
-- on its head branch where the repository proof of its head changes. The trigger function compares
-- the answers before and after; a write that leaves them marks nothing.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on merge_bot_pull_request_claims alone, which
-- stops its writes and no read. The file asks for it first and waits for it at most 3 s, so a table
-- that stays busy refuses it in seconds and the runner tries again. That is why each input table
-- has a migration of its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
-- The update trigger compares the row's own columns alone: a fill or a propagation of its
-- row-security keys (project_key, the target and copied parties) changes no decision and marks nothing.
set local lock_timeout = '3s';

create trigger verification_owe_merge_bot_pull_request_claims_insert after insert on merge_bot_pull_request_claims
  for each row execute function verification_owe_on_merge_bot_pull_request_claims();
create trigger verification_owe_merge_bot_pull_request_claims_update after update on merge_bot_pull_request_claims
  for each row when ((old.repo, old.number, old.head_sha, old.updated_at, old.body_issue_key, old.head_in_repo)
    is distinct from (new.repo, new.number, new.head_sha, new.updated_at, new.body_issue_key, new.head_in_repo))
  execute function verification_owe_on_merge_bot_pull_request_claims();
create trigger verification_owe_merge_bot_pull_request_claims_delete after delete on merge_bot_pull_request_claims
  for each row execute function verification_owe_on_merge_bot_pull_request_claims();
