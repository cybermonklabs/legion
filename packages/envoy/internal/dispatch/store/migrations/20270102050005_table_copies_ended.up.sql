-- 20270102050005_table_copies_ended.up.sql — a copy of an old table into a new one can end for good.
--
-- The release after this one closes the old tables of links while servers of this one still run. Their job would
-- then read the old tables as if nobody had saved since, and take away from the new table what was. So the migration
-- that closes an old table sets ended_at in the row of its copy first, under the lock of that row, which each step
-- of the job holds. From then on HoldTableCopy gives the copy to nobody, as if it had no row. The row itself cannot
-- go, because table_copy_open refers to it from the triggers that still stand.
--
-- The release before does not read the column, so a rollback is an image rollback.
set local lock_timeout = '500ms';

alter table public.table_copies add column ended_at timestamptz;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (ended_at) on public.table_copies to dispatch_reader;
  end if;
end
$$;
