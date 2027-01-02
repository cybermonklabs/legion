-- Gives the rows that record an event their notification back. No release needs it: each wakes its evaluator on an event. So
-- a rollback of the image needs no run of this file. Stop each build that holds the up file first, or it runs that file
-- again at its next boot.
-- Run as the migration login with libpq connection variables:
-- PGOPTIONS='-c statement_timeout=0 -c lock_timeout=5s -c search_path=public' \
--   psql -v ON_ERROR_STOP=1 -f <this-file>
-- This file owns its transaction; omit --single-transaction. Run it again when it ends on the lock timeout.
begin;
set local lock_timeout = '1s';

create or replace trigger merge_window_dispatch_changes_notify after insert on public.merge_window_dispatch_changes
  referencing new table as changed for each statement execute function public.merge_window_notify();
drop function public.merge_window_dispatch_changes_notify();

delete from public.schema_migrations where version = 20270102071501;
commit;
