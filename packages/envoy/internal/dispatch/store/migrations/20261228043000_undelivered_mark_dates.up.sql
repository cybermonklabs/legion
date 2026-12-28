-- 20261228043000_undelivered_mark_dates.up.sql — when each mark of live_undelivered_marks_owed was made.
--
-- A mark whose message does not fit its sources waits ten minutes for a write that explains it, and then every project
-- protects the message. A mark made before this file counts from the moment the file runs.
--
-- now() is evaluated once for the stored rows, so the column writes none of them again. The release before names the
-- column nowhere, and each mark that its trigger makes takes the default. An image rollback leaves the column in place.
set local lock_timeout = '3s';

alter table public.live_undelivered_marks_owed add column created_at timestamptz not null default now();

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (created_at) on public.live_undelivered_marks_owed to dispatch_reader;
  end if;
end
$$;
