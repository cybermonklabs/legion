-- replaces: 0113_repo_projects_default_and_issue_repo.up.sql sha256:1d2e48919696b2f869f6363ac5a1f5c43fd96fb8cceaa7ffb8237b5f02c08bc1
-- replaces: 0113_repo_projects_default_and_issue_repo.up.sql sha256:639bf55a3122813650c267b3824c6d25104485ecff6a4f11124fa6f7d47f5860
-- replaces: 0113_repo_projects_default_and_issue_repo.up.sql sha256:42860b1e475b759d2ab3af7540f558595cfc01da413e28f535d4991cabce2079
-- replaces: 0113_repo_projects_default_and_issue_repo.up.sql sha256:5d59d49c63bbb3e94ccd21f5dbfbd6fcdb3e8506fdcbf04e9ccc1df9f92e9739
-- replaces: 0113_repo_projects_default_and_issue_repo.up.sql sha256:352dc33bdf8f1a8f4ca320077baaf254face624e3173d811461d3e4750fe8c81
-- replaces: 0113_repo_projects_default_and_issue_repo.up.sql sha256:c9ca2bb463bf7a6073cbe3627d4e5a838312e4c4b3ef807dc6eef9d4fda9d6f6
-- `0113` was deployed with no server of the earlier release running. Do not start a release older
-- than `0113` over it again. This was `0113`'s own instruction, not the rule for the migrations
-- from `0114` onward: once `0113` was applied in production, later releases whose migrations
-- followed the rolling-release rule in `internal/dispatch/store/README.md` could roll.
-- The `0113` deploy stopped or scaled the earlier release to zero before the new release booted
-- and migrated, with a Kubernetes Deployment's `strategy: Recreate`.
-- An acyclic chain can be repaired on the release still running: `PATCH /api/v1/issues/<ancestor>`
-- with `{"parent": null}`. Pick an ancestor that still reads (its `GET` answers `200`). The patch
-- reads the issue it changes first (`api/issue_patch.go`), so a parent loop none of whose members
-- reads, which only direct SQL can write, needs a database repair:
--
--     update issues set parent_key = null where key = '<a member>';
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
