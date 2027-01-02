-- 20270102110010_verification_owe_projects.up.sql
--
-- A project's default repository, gated steps or visibility marks each issue of the project that
-- owns an open pull request owed to the verification writer.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on projects alone, which stops its writes and no
-- read. The file asks for it first and waits for it at most 3 s, so a table that stays busy refuses
-- it in seconds and the runner tries again. That is why each input table has a migration of its
-- own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
set local lock_timeout = '3s';

create trigger verification_owe_projects_update after update on projects
  for each row when ((old.default_repo, old.gated_steps, old.visibility) is distinct from (new.default_repo, new.gated_steps, new.visibility))
  execute function verification_owe_on_projects();
