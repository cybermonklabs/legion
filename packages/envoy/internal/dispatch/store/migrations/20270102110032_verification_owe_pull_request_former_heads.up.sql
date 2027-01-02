-- 20270102110032_verification_owe_pull_request_former_heads.up.sql
--
-- A pull request's former head that comes, goes or moves its head or time marks owed to the
-- verification writer the issue that owns the pull request and the issue of each open pull request
-- at its head: the CI fallback reads the former heads and their times. A new leaving time marks
-- nothing.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on pull_request_former_heads alone, which stops
-- its writes and no read. The file asks for it first and waits for it at most 3 s, so a table that
-- stays busy refuses it in seconds and the runner tries again. That is why each input table has a
-- migration of its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_pull_request_former_heads_insert after insert on pull_request_former_heads
  for each row execute function verification_owe_on_pull_request_former_heads();
create trigger verification_owe_pull_request_former_heads_update after update on pull_request_former_heads
  for each row when ((old.repo, old.number, old.head_sha, old.event_at) is distinct from (new.repo, new.number, new.head_sha, new.event_at))
  execute function verification_owe_on_pull_request_former_heads();
create trigger verification_owe_pull_request_former_heads_delete after delete on pull_request_former_heads
  for each row execute function verification_owe_on_pull_request_former_heads();
