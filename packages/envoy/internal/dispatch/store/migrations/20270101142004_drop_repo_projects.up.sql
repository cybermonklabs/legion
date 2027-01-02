-- 20270101142004_drop_repo_projects.up.sql
--
-- The table points to projects, so its drop takes ACCESS EXCLUSIVE on projects too, for a catalog-only change. At each
-- try the migration first waits half a second at most for projects alone, and then does not wait for the table that goes. So a
-- read or write of a project queues behind it for half a second at most, and the runner tries again where another transaction
-- holds either.
--
-- No .down.sql: no release at or above the rollback floor uses the table. A project keeps its repository in
-- projects.default_repo, and an issue in issues.repo.
set local lock_timeout = '500ms';
lock table public.projects in access exclusive mode;
lock table public.repo_projects in access exclusive mode nowait;
-- legion-envoy-v44.0.0 stopped using repo_projects.
-- squawk-ignore ban-drop-table
drop table public.repo_projects;
