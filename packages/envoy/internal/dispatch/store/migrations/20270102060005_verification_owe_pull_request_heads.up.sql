-- 20270102060005_verification_owe_pull_request_heads.up.sql
--
-- A pull request head row marks owed to the verification writer the issues that own the pull
-- request, before and after, where its repository, number, head, base, state, head branch or
-- ownership changes. It also marks pull requests stacked on its head branch where its head,
-- branch or state changes.
-- It marks both where the repository proof of its head (workflowstore's taskPullRepositoryProof)
-- appears, changes or becomes unread, which its event time, its check time and its verified
-- repository decide with the claim and the window facts at that head; the trigger function compares
-- the proof before and after.
--
-- The update trigger fires only where one of those columns moves: every writer of the row names
-- each column on each write, so a title, a URL or the times of a read alone mark nothing.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on pull_request_heads alone, which stops its
-- writes and no read. The file asks for it first and waits for it at most 3 s, so a table that
-- stays busy refuses it in seconds and the runner tries again. That is why each input table has a
-- migration of its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_pull_request_heads_insert after insert on pull_request_heads
  for each row execute function verification_owe_on_pull_request_heads();
create trigger verification_owe_pull_request_heads_update after update on pull_request_heads
  for each row when ((old.repo, old.number, old.head_sha, old.base_ref, old.state, old.issue_key, old.head_ref, old.read_via)
    is distinct from (new.repo, new.number, new.head_sha, new.base_ref, new.state, new.issue_key, new.head_ref, new.read_via)
    or (old.event_at, old.checked_at, old.verified_head_repository, old.verified_repository_head_sha,
      old.verified_repository_event_at)
    is distinct from (new.event_at, new.checked_at, new.verified_head_repository, new.verified_repository_head_sha,
      new.verified_repository_event_at))
  execute function verification_owe_on_pull_request_heads();
create trigger verification_owe_pull_request_heads_delete after delete on pull_request_heads
  for each row execute function verification_owe_on_pull_request_heads();
