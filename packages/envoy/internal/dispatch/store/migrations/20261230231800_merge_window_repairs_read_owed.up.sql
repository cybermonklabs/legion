-- Whether the window owes the read the row names: true on each row this release writes, or takes
-- over. The release before upserts a repair with reason 'mergeable' on each open pull request
-- event whose mergeable answer it lacks, which nothing owes any more, and that upsert replaces the
-- reason of a row already there and adds a microsecond to its owed_at, so neither field tells its
-- rows from this release's. That release never names read_owed: its insert leaves it false and its
-- upsert keeps the value there. The repair pass (windowRepairsDue, owedWindowRepairs) and the
-- snapshot's owed time read only rows where it is true, and a repair this release owes over a
-- false row takes its own reason and owed_at. The pass leaves false rows to the release before;
-- the cleanup of closed pull requests deletes them.
-- Rollout: a column with a constant default, which rewrites no row and keeps every insert and
-- upsert of the release before valid; that release never reads it. The catalog change holds
-- merge_window_repairs ACCESS EXCLUSIVE for its catalog write.
alter table merge_window_repairs add column read_owed boolean not null default false;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (read_owed) on public.merge_window_repairs to dispatch_reader;
  end if;
end
$$;
