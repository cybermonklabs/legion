-- Restore this trigger and the search queue notification trigger before
-- serving a build without events.LogWaker. Stop every trigger-removal build
-- first: deleting this version makes that build remove it at its next boot.
-- A rollback to an after-commit wake build needs no schema rollback.
-- Run as the migration login with libpq connection variables:
-- PGOPTIONS='-c statement_timeout=0 -c lock_timeout=5s -c search_path=public' \
--   psql -v ON_ERROR_STOP=1 -f <this-file>
-- This file owns its transaction; omit --single-transaction.
begin;
set local lock_timeout = '1s';

create function public.events_notify() returns trigger language plpgsql as $$
begin
  perform pg_notify('dispatch_events', '');
  return null;
end $$;
create trigger events_notify after insert on public.events
  for each statement execute function public.events_notify();

delete from public.schema_migrations where version = 20261229075750;
commit;
