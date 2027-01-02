-- 20270102060006_verification_owe_merge_window_repositories.up.sql
--
-- The merge window's repository row marks owed to the verification writer each issue with an open
-- pull request of the repository, where the row comes or goes or its base commit or default branch
-- moves: the window's facts count only beside it, and a stacked or carried decision reads both.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on merge_window_repositories alone, which stops
-- its writes and no read. The file asks for it first and waits for it at most 3 s, so a table that
-- stays busy refuses it in seconds and the runner tries again. That is why each input table has a
-- migration of its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_merge_window_repositories_insert after insert on merge_window_repositories
  for each row execute function verification_owe_on_merge_window_repositories();
create trigger verification_owe_merge_window_repositories_update after update on merge_window_repositories
  for each row when ((old.repo, old.base_sha, old.default_branch) is distinct from (new.repo, new.base_sha, new.default_branch))
  execute function verification_owe_on_merge_window_repositories();
create trigger verification_owe_merge_window_repositories_delete after delete on merge_window_repositories
  for each row execute function verification_owe_on_merge_window_repositories();
