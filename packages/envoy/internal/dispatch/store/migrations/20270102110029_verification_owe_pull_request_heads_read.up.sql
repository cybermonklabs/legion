-- 20270102110029_verification_owe_pull_request_heads_read.up.sql
--
-- A pull request head row marks owed to the verification writer the issues that read its pull
-- request whatever issue the row names: the issue whose task binds it and each issue whose link
-- names it, where the row comes or goes or its repository, number, head, base, state, issue, head
-- branch, read repository or repository proof moves. Those columns' marks of the row's own issues
-- stay with the earlier head-row trigger (20270102060005). Where a column that the task workflow
-- reads and that trigger does not watch moves (the merge commit and time, the attribution's
-- completeness, the GitHub ids, the base commit and its proof, the opening and closing times), it
-- marks the row's own issues and the open pull requests at its head as well. Where the row's fact
-- time moves across the creation of an issue whose link names the pull request by its issue number,
-- it marks that issue.
--
-- The update trigger fires only where one of those columns moves: a title, a URL or a read time
-- alone marks nothing. The function compares the repository proof before and after where only its
-- columns move.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on pull_request_heads alone, which stops its
-- writes and no read. The file asks for it first and waits for it at most 3 s, so a table that
-- stays busy refuses it in seconds and the runner tries again. That is why each input table has a
-- migration of its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_pull_request_heads_read_insert after insert on pull_request_heads
  for each row execute function verification_owe_on_pull_request_heads_read();
create trigger verification_owe_pull_request_heads_read_update after update on pull_request_heads
  for each row when ((old.repo, old.number, old.head_sha, old.base_ref, old.state, old.issue_key, old.head_ref, old.read_via)
      is distinct from (new.repo, new.number, new.head_sha, new.base_ref, new.state, new.issue_key, new.head_ref, new.read_via)
    or (old.event_at, old.checked_at, old.verified_head_repository, old.verified_repository_head_sha,
      old.verified_repository_event_at, old.facts_at)
      is distinct from (new.event_at, new.checked_at, new.verified_head_repository, new.verified_repository_head_sha,
      new.verified_repository_event_at, new.facts_at)
    or (old.attribution_complete, old.merge_commit_sha, old.merged_at, old.pull_repository_id, old.pull_request_id,
      old.opened_at, old.closed_at, old.base_sha, old.base_sha_head, old.base_sha_ref, old.base_sha_event_at,
      old.base_sha_unordered)
      is distinct from (new.attribution_complete, new.merge_commit_sha, new.merged_at, new.pull_repository_id, new.pull_request_id,
      new.opened_at, new.closed_at, new.base_sha, new.base_sha_head, new.base_sha_ref, new.base_sha_event_at,
      new.base_sha_unordered))
  execute function verification_owe_on_pull_request_heads_read();
create trigger verification_owe_pull_request_heads_read_delete after delete on pull_request_heads
  for each row execute function verification_owe_on_pull_request_heads_read();
