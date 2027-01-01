-- 20270101063000_check_results_commit_repository_id.up.sql
--
-- A result of an after_merge or default_branch check records GitHub's id of the repository its commit
-- was found in (commit_repository_id): GitHub's answer, when the result was recorded, for the name
-- the record took the commit under (commit_repo, or the issue's repository where commit_repo is
-- null). GitHub keeps a repository's id across a rename, and a repository that later takes the old
-- name has another, so a results read that crosses names takes a result as the issue's own only where
-- this id is the one the issue's project recorded. Null where the record read no id: on every row
-- stored before this migration, on a result of another check, and where GitHub did not answer.
--
-- Additive: a nullable column with no default rewrites no row, and the release before writes none.
set local lock_timeout = '500ms';
alter table check_results add column commit_repository_id bigint;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (commit_repository_id) on check_results to dispatch_reader;
  end if;
end
$$;
