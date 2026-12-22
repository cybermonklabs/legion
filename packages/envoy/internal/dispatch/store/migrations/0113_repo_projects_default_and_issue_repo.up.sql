-- replaces: 0113_repo_projects_default_and_issue_repo.up.sql sha256:1d2e48919696b2f869f6363ac5a1f5c43fd96fb8cceaa7ffb8237b5f02c08bc1
--
-- 0113_repo_projects_default_and_issue_repo.up.sql — a project's default repository and an issue's own.
--
-- A project maps many repositories (0005), and this migration let it name at most one of them its
-- default (repo_projects.is_default). Since 20261119000230 the default is projects.default_repo,
-- which need not be a repository the project maps; an issue with no repository of its own and none
-- on its parent chain within its project resolves to it. This migration made an
-- issue's own repository a mapping of its project with the composite foreign key
-- issues_repo_mapped_to_project, so a mapping an issue named could be neither deleted nor moved to
-- another project (23503, which the API answered REPO_PROJECT_IN_USE). 20261112004945 dropped that
-- key, and an issue may now name a repository its project does not map. Resolution through the
-- parent chain follows one rule (refs.IssueRepoTerms), as component attachments do (0038). The
-- issue page walks the chain on read. A listing of the present that names an `advances` key, once
-- the fills of priority_members and issue_resolved (20261205103100) are done, reads each issue's
-- resolution through the chain from issue_resolved, which issue_resolved_recompute wrote by that
-- rule; every other listing walks the chain.
--
-- An issue sits at most 32 links below its root (parentDepthCap, api/issue_parent.go). A release
-- before this one let a create build a chain of any depth; this one refuses to build one
-- (refuseParentTooDeep). A chain past the cap fails the read of an issue whose repository walk
-- reaches the cap with no repository named and links still above it (below). So the migration
-- first refuses while any issue sits deeper, or in a parent loop, naming up to 20 of them and the
-- repair, and applies nothing.
-- replaces: 0113_repo_projects_default_and_issue_repo.up.sql sha256:639bf55a3122813650c267b3824c6d25104485ecff6a4f11124fa6f7d47f5860
-- replaces: 0113_repo_projects_default_and_issue_repo.up.sql sha256:42860b1e475b759d2ab3af7540f558595cfc01da413e28f535d4991cabce2079
-- replaces: 0113_repo_projects_default_and_issue_repo.up.sql sha256:5d59d49c63bbb3e94ccd21f5dbfbd6fcdb3e8506fdcbf04e9ccc1df9f92e9739
-- replaces: 0113_repo_projects_default_and_issue_repo.up.sql sha256:352dc33bdf8f1a8f4ca320077baaf254face624e3173d811461d3e4750fe8c81
-- replaces: 0113_repo_projects_default_and_issue_repo.up.sql sha256:c9ca2bb463bf7a6073cbe3627d4e5a838312e4c4b3ef807dc6eef9d4fda9d6f6
--
-- It takes both tables it changes in ACCESS EXCLUSIVE before it counts, and holds them to commit,
-- so no earlier release's write commits between the count and the ALTERs: a create that commits
-- while this waits for the lock is in the count. ACCESS EXCLUSIVE, not EXCLUSIVE, because the
-- ALTER TABLEs below take it anyway, and taking it later would be an upgrade an old server's
-- read-then-write transaction on issues can deadlock with (the read granted beside EXCLUSIVE, the
-- write then queued behind it). repo_projects first, as the earlier release's mapping writes
-- touch it alone and its one read of it outside them holds no transaction. Reads of both tables
-- queue for as long as the count and the ALTERs take. The runner's lock_timeout
-- (pgmigrate.LockTimeout) bounds each attempt's wait for the lock. The runner retries a timed-out
-- attempt within pgmigrate.LockTimeoutRetryBudget, and fails the boot only once that budget is
-- spent.
--
-- Only this release's API holds the cap; nothing here does. An earlier release serving once this
-- commits, left running or started again by a rollback, could build a chain past it again, so the
-- earlier release stops before this one boots and a failed deploy recovers forward (the Compose
-- auto-deployer, below). A chain built anyway, or by direct SQL, can fail the reads of its issues
-- (500) until it is repaired (the chain repair, below): the read of an issue fails where its
-- repository walk (refs.IssueRepoTerms) reaches the cap with no repository named and links still
-- above it.
--
-- `0113` adds `repo_projects.is_default` and `issues.repo`. A write exceeding the
-- parent-chain cap answers `409 PARENT_INPUT` on `/api/v1` and `409 PARENT_TOO_DEEP` on `/api/v2`.
--
-- `0113` was deployed with no server of the earlier release running. Do not start a release older
-- than `0113` over it again. This was `0113`'s own instruction, not the rule for the migrations
-- from `0114` onward: once `0113` was applied in production, later releases whose migrations
-- followed the rolling-release rule in `internal/dispatch/store/README.md` could roll.
-- The `0113` deploy stopped or scaled the earlier release to zero before the new release booted
-- and migrated, with a Kubernetes Deployment's `strategy: Recreate`.
--
-- Boot has no check that refuses a schema newer than the binary knows. The runner applies the
-- migrations the build knows whose versions are not recorded (`Store.Migrate` and `migrateSet` in
-- `internal/dispatch/store/store.go`, and `internal/pgmigrate`); it can read recorded versions it
-- does not apply. A chain beyond the cap can fail reads of affected issues with `500`, including a
-- project list containing them.
--
-- An acyclic chain can be repaired on the release still running: `PATCH /api/v1/issues/<ancestor>`
-- with `{"parent": null}`. Pick an ancestor that still reads (its `GET` answers `200`). The patch
-- reads the issue it changes first (`api/issue_patch.go`), so a parent loop none of whose members
-- reads needs a database repair. Direct SQL can write such a loop. So can two reparents that race
-- when at least one is by a server of a build that does not take the deployment-wide dependency
-- lock (lockDeploymentIssueDependencies in `api/issue_parent.go`). The repair:
--
--     update issues set parent_key = null where key = '<a member>';
--
-- The Compose auto-deployer (`deploy/scripts/autodeploy.sh`) enforces both deployment rules.
-- Compose replaces the old `dispatch` container rather than running two builds side by side. When a
-- deploy fails, the script stops the failed container and confirms the stop before reading the
-- schema. If the set of applied migrations has changed from the previous image's baseline, it
-- refuses to start that image again and exits `1` for a forward recovery.
lock table repo_projects, issues in access exclusive mode;

do $$
declare
	deep_count bigint;
	deep_keys text;
begin
	with recursive walk as (
		select key, parent_key, 0 as depth from issues
		union all
		select w.key, i.parent_key, w.depth + 1
		from walk w join issues i on i.key = w.parent_key
		where w.depth < 32
	), deep as (
		select w.key, i.project_key, i.number
		from walk w join issues i on i.key = w.key
		where w.depth = 32 and w.parent_key is not null
	)
	select count(*), (select string_agg(named.key, ', ') from (select key from deep order by project_key, number limit 20) named)
	into deep_count, deep_keys
	from deep;
	if deep_count > 0 then
		raise exception using
			errcode = 'check_violation',
			message = format(
				'0113 refuses: %s issue(s) sit more than 32 links below their root, or in a parent loop: %s%s. '
				'This release refuses a parent chain longer than 32 links and fails every read of an issue past one. '
				'Detach each chain first, on the release running now: PATCH /api/v1/issues/<ancestor> with {"parent": null}, '
				'choosing ancestors that leave no issue more than 32 links below its root; then deploy again.',
				deep_count, deep_keys,
				case when deep_count > 20 then format(' and %s more', deep_count - 20) else '' end);
	end if;
end $$;
alter table repo_projects add column is_default boolean not null default false;
create unique index repo_projects_default_per_project on repo_projects (project) where is_default;
alter table repo_projects add constraint repo_projects_repo_project_key unique (repo, project);
alter table issues add column repo text;
alter table issues add constraint issues_repo_mapped_to_project
  foreign key (repo, project_key) references repo_projects (repo, project);
create index issues_repo on issues (repo) where repo is not null;
