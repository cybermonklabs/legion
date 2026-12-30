-- 20261230104500_pull_request_heads_commit_keys_base_sha.up.sql: the base commit that the stored
-- commit keys of a pull request's head belong to.
--
-- commit_keys_base_sha is the commit that GitHub counted the commits of commit_keys from, where the
-- read named it: an event of a pull request names its base commit, and the comparison of that commit
-- and the head names both. Such keys answer only an event that names the same base commit, since a
-- head that keeps its commit can get another base commit, and other commits with it. Null is keys
-- that a read filed under the base branch alone: they answer each event of that head and branch.
--
-- The release before reads and writes no such column. While it serves beside this one, it answers an
-- event at another base commit from the keys of the first, and keys that it writes stand beside the
-- base commit of the keys before them, so an event asks GitHub again.
--
-- Locks: ACCESS EXCLUSIVE on pull_request_heads for this short transaction. A nullable column
-- without a default rewrites no row.
alter table public.pull_request_heads
  add column commit_keys_base_sha text;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (commit_keys_base_sha) on public.pull_request_heads to dispatch_reader;
  end if;
end
$$;
