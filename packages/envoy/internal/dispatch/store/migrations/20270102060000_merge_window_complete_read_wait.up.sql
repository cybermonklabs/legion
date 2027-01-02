-- 20270102060000_merge_window_complete_read_wait.up.sql: how long the merge window waits after a
-- complete read of a repository that failed.
--
-- complete_read_failures counts the complete reads of the repository that failed in a row.
-- complete_read_wait is the number of passes that begin before the next one: each failure sets it to
-- 1, 2, 4, 8 and then 12 passes of 5 minutes, and each pass takes one off. A complete read that
-- succeeds sets both to 0. The server that makes a pass changes from one to the next, so the count
-- cannot live in a process.
--
-- The release before neither reads nor writes the columns, and it reads the repository at each pass
-- that owes a complete read, as it did. Locks: this one small table, under a short lock_timeout.
set local lock_timeout = '3s';
alter table public.merge_window_reconcile_attempts
  -- squawk-ignore adding-field-with-default
  add column complete_read_failures integer not null default 0,
  -- squawk-ignore adding-field-with-default
  add column complete_read_wait integer not null default 0;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (complete_read_failures, complete_read_wait) on public.merge_window_reconcile_attempts to dispatch_reader;
  end if;
end
$$;
