-- Restore this trigger and the event notification trigger before serving a
-- build whose readers of the event log wait for a notification: one without
-- events.LogWaker, or one whose event stream relay listens on dispatch_events.
-- Stop every trigger-removal build first: deleting this version makes that
-- build remove the trigger at its next boot.
-- A rollback to a build that wakes every reader from events.LogWaker needs no
-- schema rollback.
-- Run it before the down file of 20261229060000, which grants EXECUTE on this
-- function. PUBLIC gets no EXECUTE here, as 20261229060000 leaves it.
-- Run as the migration login with libpq connection variables:
-- PGOPTIONS='-c statement_timeout=0 -c lock_timeout=5s -c search_path=public' \
--   psql -v ON_ERROR_STOP=1 -f <this-file>
-- This file owns its transaction; omit --single-transaction. Run it again when
-- it ends on the lock timeout.
begin;
set local lock_timeout = '1s';

create function public.search_items_queue_notify() returns trigger language plpgsql as $$
begin
  if exists (select from search_items_queue_added) then
    perform pg_notify('dispatch_events', '');
  end if;
  return null;
end
$$;
revoke execute on function public.search_items_queue_notify() from public;
create trigger search_items_queue_notify after insert on public.search_items_queue
  referencing new table as search_items_queue_added
  for each statement execute function public.search_items_queue_notify();

delete from public.schema_migrations where version = 20270101005900;
commit;
