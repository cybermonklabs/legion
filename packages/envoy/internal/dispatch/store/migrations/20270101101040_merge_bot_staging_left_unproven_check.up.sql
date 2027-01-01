-- merge_bot_staging_left.unproven_check: true where the departure's test names a check of the
-- member's issue that the test of its group did not prove, not a test that failed. The landing
-- writes it where it finds such a check (mergebot's proveGroupTargets), and the tell words that
-- departure as an unproven check. It replaces a guess from the test's name.
--
-- Rollout: a column with a constant default rewrites no row, and the release before this one names
-- its columns in every insert. That release reads no such column and words each departure from its
-- test's name. The catalog change holds merge_bot_staging_left ACCESS EXCLUSIVE for its catalog
-- write, and it locks no other table (README, busy_tables.txt). The way back is an image rollback,
-- or the .down.sql file.
set local lock_timeout = '3s';
alter table public.merge_bot_staging_left add column unproven_check boolean not null default false;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (unproven_check) on public.merge_bot_staging_left to dispatch_reader;
  end if;
end
$$;
