-- 20261130181114 adds issues_repo_lower not valid, which reads and rewrites no row. Postgres tests
-- the check on every row a later insert or update of issues writes, so the count is the issues it
-- refuses from then on, those whose repository is not lower case: each fails its next write, and
-- fails the validation that follows. A null repository passes the check and counts nothing.
-- issues.repo is 0113_repo_projects_default_and_issue_repo's, which ships in an earlier release.
select count(*)
from issues
where repo <> lower(repo);
