-- 20270102110031_verification_owe_repository_default_branches.up.sql
--
-- A cached default branch that comes, goes, changes or is read again marks owed to the verification
-- writer each issue with an open pull request of the repository where it changes which default
-- branch a task reads, beside the merge window's row. A read that keeps the choice marks nothing.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on repository_default_branches alone, which stops
-- its writes and no read. The file asks for it first and waits for it at most 3 s, so a table that
-- stays busy refuses it in seconds and the runner tries again. That is why each input table has a
-- migration of its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_repository_default_branches_insert after insert on repository_default_branches
  for each row execute function verification_owe_on_repository_default_branches();
create trigger verification_owe_repository_default_branches_update after update on repository_default_branches
  for each row when ((old.repo, old.default_branch, old.read_at) is distinct from (new.repo, new.default_branch, new.read_at))
  execute function verification_owe_on_repository_default_branches();
create trigger verification_owe_repository_default_branches_delete after delete on repository_default_branches
  for each row execute function verification_owe_on_repository_default_branches();
