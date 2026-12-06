-- 20261206090023_check_states_owe_projects.up.sql
--
-- An update of a project's default_repo that changes it marks the check states owed of each issue
-- of the project that holds an open attributed head or a link naming a pull request
-- (check_states_owe_project, 20261206090012_check_states): an issue whose parent chain names no
-- repository resolves to the project's default (refs.IssueRepoTerms), which decides which linked
-- pull requests are heads of the issue and where a result that names no repository of its commit
-- is placed.
--
-- Its own migration, so the transaction holds projects' SHARE ROW EXCLUSIVE alone, for the catalog
-- write, which the census admits as catalog-only. The census answers 0.
create trigger check_states_owe_project after update of default_repo on projects
  for each row when (old.default_repo is distinct from new.default_repo)
  execute function check_states_owe_project();
