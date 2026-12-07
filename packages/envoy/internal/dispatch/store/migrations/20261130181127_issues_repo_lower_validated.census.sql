-- 20261130181127 validates issues_repo_lower, reading every row of issues. The count is the rows
-- the check refuses, an issue whose repository is not lower case: one fails the validation, and
-- the boot with it. A null repository passes the check and counts nothing. issues.repo is
-- 0113_repo_projects_default_and_issue_repo's, which ships in an earlier release.
select count(*)
from issues
where repo <> lower(repo);
