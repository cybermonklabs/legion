-- 20270102110009_verification_owe_issues.up.sql
--
-- An issue's repository, parent or project marks the issue, and each issue below it that takes its
-- repository from it, owed to the verification writer.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on issues alone, which stops its writes and no
-- read. The file asks for it first and waits for it at most 3 s, so a table that stays busy refuses
-- it in seconds and the runner tries again. That is why each input table has a migration of its
-- own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_issues_update after update of repo, parent_key, project_key on issues
  for each row when ((old.repo, old.parent_key, old.project_key) is distinct from (new.repo, new.parent_key, new.project_key))
  execute function verification_owe_on_issues();
