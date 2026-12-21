-- 20261218051747_project_default_repo_ids.up.sql — GitHub's ids of a project's default repository.
--
-- One row a project, for repo, the default repository it was written for, as projects.default_repo
-- held it then: either repo_id and owner_id, GitHub's ids of that repository and of the account that
-- owns it, or refusal, why Dispatch recorded no ids for it. A read takes the row only where repo is
-- still the project's default repository, so a row written for an earlier default is never read for
-- a later one.
--
-- A person's set of the default repository reads both ids through Dispatch's GitHub App and writes
-- the ids in its transaction. A project with no row for its default, every project after this
-- migration among them, gets one from Dispatch's fill, at boot and every interval after
-- (api.RunDefaultRepositoryIDsFill), never from a CI job's write: the fill reads the ids through the
-- App, checks them against the ids Dispatch recorded for that name before (every
-- pull_request_texts.base_repo_id, and github_repository_visibility.repository_id, which keeps only
-- the latest id read for the name), and writes the ids where none disagrees, or a refusal, and no
-- ids, where one does. A read GitHub refuses or does not answer writes no row, and the next pass
-- reads again, as an App installed or a suspension lifted later lets it pass. A person's set
-- replaces a refusal with the ids; the fill never does. The fill repeats so that a GitHub failure
-- at boot does not hold a project's writes until the next restart.
-- The results route holds a CI job's GitHub Actions token's repository_id and repository_owner_id to
-- the ids; a project with a refusal, or with no row yet, writes no result. A name Dispatch never
-- recorded an id for is taken as GitHub names it at the fill.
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
  repo_id bigint check (repo_id > 0),
  owner_id bigint check (owner_id > 0),
  refusal text check (refusal <> ''),
  check ((repo_id is not null and owner_id is not null and refusal is null)
      or (repo_id is null and owner_id is null and refusal is not null))
);
