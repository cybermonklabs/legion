-- 20261130181114_issues_repo_lower.up.sql — issues_repo_lower, the check that issues.repo is lower case, added not valid (INFRA-6168).
--
-- dispatch_repo_visible (20261128165628_row_security_functions) compares a repository without
-- case by the lower case form of the name it is given, so the read keeps issues_repo. It rests on
-- both columns it reads holding that form: projects.default_repo by its own check, and issues.repo
-- by issues_repo_lower, which this migration adds and the next one validates.
--
-- The check is added not valid, a catalog write that reads no row, so the census admits the
-- migration at any table size. It takes ACCESS EXCLUSIVE on issues for the moment it runs, under
-- the runner's lock_timeout, and rewrites no row. From then on Postgres tests the check on every
-- row an insert or an update of issues writes, so a later write of an issue whose repository is
-- not lower case fails; the census counts those issues, and the repair is then a migration that
-- lowers them first. Every writer of the release before this one already stores the lower case
-- form (api's parseIssueRepo through refs.ExternalRepo, then renamedRepo, and the boot's rename
-- pass, whose rename targets store.ReadRepoRenames lowers), so that release writes no row the
-- check refuses and runs beside it unchanged, and rollback is an image rollback.

-- The smallest whole second at which one attempt at this lock was granted in at least 90% of the
-- times of each sample of the production database's locks (94.1% and 91.4%); the lock test's
-- heldTableWaits gives the samples and their waits.
set local lock_timeout = '17s';

alter table public.issues add constraint issues_repo_lower check (repo = lower(repo)) not valid;
