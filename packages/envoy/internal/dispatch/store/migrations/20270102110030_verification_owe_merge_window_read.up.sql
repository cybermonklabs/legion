-- 20270102110030_verification_owe_merge_window_read.up.sql
--
-- A merge window read of a repository marks owed to the verification writer each issue with an open
-- pull request of the repository where its read time changes which default branch a task reads: the
-- cached branch where its read is at least as new as the window's, and the window's otherwise. A
-- move of the window's own branch, base or repository marks through the earlier window trigger
-- (20270102060006), so this one fires only where the read time alone moves.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on merge_window_repositories alone, which stops
-- its writes and no read. The file asks for it first and waits for it at most 3 s, so a table that
-- stays busy refuses it in seconds and the runner tries again. That is why each input table has a
-- migration of its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_merge_window_read_update after update on merge_window_repositories
  for each row when (old.read_at is distinct from new.read_at
    and (old.repo, old.base_sha, old.default_branch) is not distinct from (new.repo, new.base_sha, new.default_branch))
  execute function verification_owe_on_merge_window_read();
