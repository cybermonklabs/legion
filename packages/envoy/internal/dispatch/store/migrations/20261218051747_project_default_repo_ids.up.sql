-- 20261218051747_project_default_repo_ids.up.sql — GitHub's ids of a project's default repository.
--
-- One row a project: repo, the default repository the ids were read for, as projects.default_repo
-- held it then, and repo_id and owner_id, GitHub's ids of that repository and of the account that
-- owns it. A read takes the row only where repo is still the project's default repository, so a
-- row recorded for an earlier default is never read for a later one.
--
-- A set of the default repository reads both ids through Dispatch's GitHub App and writes the row
-- in its transaction. A project with no row, every project after this migration among them, gets
-- one at the results route's first write of a CI job's GitHub Actions token, from the same App's
-- first read; the route holds each such token's repository_id and repository_owner_id to the row.
-- Once a row is recorded, a repository another account registers under the same name writes no
-- result; a takeover of the name before the first read is recorded as the repository.
--
-- A table of its own, not columns of projects: adding a column takes ACCESS EXCLUSIVE on projects,
-- which waits behind every read of the release that still serves while this one rolls, and holds
-- every later read and write of projects behind it. The table has no foreign key to projects:
-- creating one takes SHARE ROW EXCLUSIVE on projects, which waits on its writers, and a project is
-- never deleted. A new table holds no row, so nothing existing is refused or rewritten, no lock is
-- taken on projects, and the release before this one neither reads nor writes it. The migration
-- reads no GitHub and writes no row.
create table project_default_repo_ids (
  project text primary key,
  repo text not null,
  repo_id bigint not null check (repo_id > 0),
  owner_id bigint not null check (owner_id > 0)
);
