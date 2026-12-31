-- 20261231163536_merge_window_code_owners_owed_at.up.sql
--
-- The time Dispatch last applied a push to the default branch that owes the CODEOWNERS file a read:
-- a forced push, one that creates or deletes the branch, one whose commits touch the file or are too
-- many to tell, or one that does not say. A reconcile or repair pass reads it as it begins, and
-- where the stored tip moved during the pass, it stores the file it read only where GitHub answered
-- the tip the pass began with and this time and code_owners_owed are still as it read them. A push
-- that says it does not touch the file changes neither, so the file at the tip the pass read is the
-- file at the tip the push stored, and the read counts.
--
-- Additive: a nullable column with no default is a catalog change that rewrites no row. The release
-- before names its columns of merge_window_repositories and never reads this one, so rollback is
-- the image alone. While that release applies pushes, it sets code_owners_owed without this time; a
-- pass of this release then refuses the read only where that push turned the flag on, and a read
-- raced by such a push to a repository that already owed the file counts, as that release counts it.
-- The catalog change holds merge_window_repositories ACCESS EXCLUSIVE for its catalog write, and its
-- wait for that lock stops at 3 s, so the table's reads and writes queue behind it no longer than
-- that.

set local lock_timeout = '3s';
alter table merge_window_repositories add column code_owners_owed_at timestamptz;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (code_owners_owed_at) on merge_window_repositories to dispatch_reader;
  end if;
end
$$;
