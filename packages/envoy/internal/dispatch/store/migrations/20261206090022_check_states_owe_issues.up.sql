-- 20261206090022_check_states_owe_issues.up.sql
--
-- An update of an issue's repo, parent_key or project_key that changes one of them marks the check
-- states owed of the issue and of each issue below it whose repository walk climbs to it, where
-- that issue holds an open attributed head or a link naming a pull request
-- (check_states_owe_issue_tree, 20261206090012_check_states): the repository each of them resolves
-- to may have changed (refs.IssueRepoTerms), and it decides which linked pull requests are heads of
-- the issue (delivery's linkedPullRequestTerms) and where a result that names no repository of its
-- commit is placed. An update that names none of the three columns, as an event's append does,
-- fires nothing.
--
-- Its own migration, so the transaction holds issues' SHARE ROW EXCLUSIVE alone, for the catalog
-- write, which the census admits as catalog-only. The census answers 0.
create trigger check_states_owe_issue_tree after update of repo, parent_key, project_key on issues
  for each row when ((old.repo, old.parent_key, old.project_key) is distinct from (new.repo, new.parent_key, new.project_key))
  execute function check_states_owe_issue_tree();
