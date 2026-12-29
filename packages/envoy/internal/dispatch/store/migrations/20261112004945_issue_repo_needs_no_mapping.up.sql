-- replaces: 20261112004945_issue_repo_needs_no_mapping.up.sql sha256:52989a93557bd0e493b7c96249b0d17d1e8af6bb9363d2cd494d582a81840ba6
-- replaces: 20261112004945_issue_repo_needs_no_mapping.up.sql sha256:bbf41fd85e341a100388448c87ed46a289b6cfa52c59cd96e34ad05cae9cc750
-- replaces: 20261112004945_issue_repo_needs_no_mapping.up.sql sha256:ca65723248820c2fce258c4f3e538737f1b090c56cb7e74b56ae8e5606f7f349
-- Rollback cost. A build from before this release reads and writes issues.repo exactly as it did,
-- and its own mapping check still refuses an unmapped repository on a create and on a patch, so
-- it serves on the schema this drop leaves; what it loses is the database's half of a rule its
-- code still holds. What a rollback cannot undo for free is the rows this release stored: an
-- issue naming a repository its project does not map is a row the foreign key would have refused,
-- so putting the constraints back fails while any such issue exists. A rollback that must restore
-- them clears those rows first, on the release still serving: `update issues set repo = null
-- where repo is not null and (repo, project_key) not in (select repo, project from
-- repo_projects)`, which costs those issues their own repository and leaves them resolving
-- through their parent chain and their project's default again. That is the rollback cost of a
-- contracting drop, as 0141_drop_broadcast_idempotency_keys and
-- 20261110004829_drop_default_branch_commits each have one
-- (`internal/dispatch/store/README.md`).
alter table issues drop constraint issues_repo_mapped_to_project restrict;
alter table repo_projects drop constraint repo_projects_repo_project_key restrict;
