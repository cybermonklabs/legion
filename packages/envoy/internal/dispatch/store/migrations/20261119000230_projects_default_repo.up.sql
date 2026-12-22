-- replaces: 20261119000230_projects_default_repo.up.sql sha256:9e4f0178e37c786bebf43196ad4ccf9889eab0cbd5ab4833f0175e014f9ea5ef
-- replaces: 20261119000230_projects_default_repo.up.sql sha256:a980e008d6197d2d90b2bee1573ed4978ec1011c52f5e13c0de0a669bddd204e
--
-- 20261119000230_projects_default_repo.up.sql — a project's default repository, on the project.
--
-- INFRA-4402: Dispatch stops reading the repository mapping (repo_projects, 0005) for a project's
-- default repository. This column holds it instead: the `owner/name` an issue resolves to when
-- neither the issue nor an issue on its parent chain names a repository of its own, or null for a
-- project with no default. The check holds it to the form the mapping's writes stored, never empty
-- and in lower case, as 0116 holds default_assignee.
--
-- The fill copies each project's default from the mapping: the repository of the repo_projects row
-- that carries is_default. repo_projects_default_per_project (0113) admits one such row per
-- project, so each project takes one value or none. A default the check refuses fails the fill, and
-- the boot with it. The migration only reads repo_projects and writes no row of it, so a build
-- that still reads the mapping sees the same rows, and a rollback finds it as it was. The only
-- rows it writes are those of projects. A default that the release before this one writes to the
-- mapping after this commits stays in the mapping alone.
--
-- The release before this one names its own columns of projects in every read and write, so it
-- serves on this schema, and a project it creates has a null default_repo, which reads as no
-- default: the rule 0116_project_default_assignee states.
--
-- The ALTER takes projects' ACCESS EXCLUSIVE lock, and the migration holds it to commit, the fill
-- included. projects holds one row per project, so the fill is short, and the runner's
-- lock_timeout (pgmigrate.LockTimeout) bounds the wait for the lock. The fill takes no lock on
-- repo_projects above ACCESS SHARE. The identifier is the UTC moment this was written, as
-- `migrationid` requires of every migration past the numbered series.
--
-- `refs.IssueRepoResolved` reads the default repository. The nonempty lower-case check matches the
-- form `parseIssueRepo` writes. The copy leaves each issue resolving to the same repository as
-- before.
--
-- At that rollout, neither the Legion daemon still reading `GET /api/v1/settings/repo-projects` at
-- boot nor a rolled-back build saw a default set after the migration; the write was on the project
-- alone. This release did not read defaults the previous release still wrote to the mapping during
-- the roll. The copy fills a column only this release reads and changes no value any reader had.
-- replaces: 20261119000230_projects_default_repo.up.sql sha256:ccad4afc07bcb40c3f174fa1b39c82807f07d6bd3ecd85c10a4cd94643dbd9d5
-- replaces: 20261119000230_projects_default_repo.up.sql sha256:7a4b30f87f2ec03341d5a2ac12cce64463575b60ad3f7b5fdb2192337fa36ba4
-- replaces: 20261119000230_projects_default_repo.up.sql sha256:29705fa835131168b93caa45d3053fcfd8c82a26d5e3f90c65a05445ce08a786
-- replaces: 20261119000230_projects_default_repo.up.sql sha256:34abec6f2684932423b4660c7d7b7e72f00dd5e325fc3a17178284bb0be1582e
--
-- The same release ended writes of rename pairs in `repo_projects.renamed_to`.
-- Until a later release removed the rename pass, the server read the pairs once at boot, and a
-- boot task wrote the new name of each pair in place of the old name in Dispatch's stored
-- repository fields before the server served. Until then, writes of those fields also stored the
-- new name, and readers of repository names read each name under the new name of its pair.
-- After the removal, the server read no pair, and no write or read put a new name in place of an
-- old one: a stored name stayed as it was stored.

alter table projects add column default_repo text
  check (default_repo <> '' and default_repo = lower(default_repo));

update projects p
set default_repo = r.repo
from repo_projects r
where r.project = p.key and r.is_default;
