-- A statement that queues a row of search_items_queue notifies dispatch_events (api.EventsChannel)
-- at its commit with the empty payload, once whatever number of rows it queued, and a statement
-- that queued none notifies nothing. The worker that drains the queue (api.RunSearchItemsWorker)
-- waits on that channel between its passes; its pass at boot and its pass after each LISTEN of the
-- listener hub drain what was queued while no process listened.
--
-- The channel and the payload are the ones every insert of events sends (0107_events_notify), and
-- Postgres delivers one notification for each channel and payload a transaction signals, however
-- many times it signals them. So a transaction that appends an event beside its queue row adds no
-- notification to its commit, and a write that appends none, a restore at boot, a fill, or a write
-- of SQL alone, still wakes the worker in its own commit. A dedicated channel would add a second
-- notification to every write that appends an event. Each other listener on dispatch_events then
-- wakes on a write that appends no event too, and reads its durable inputs again for nothing.
--
-- The trigger reads the rows its statement inserted through a transition table, since a statement
-- trigger fires for a statement that inserted no row too. Every queue row is inserted by one of
-- 20261201082432's row triggers inside the writer's transaction, whichever build wrote it, so a
-- write of the release before notifies as well.
--
-- Creating the trigger takes search_items_queue's SHARE ROW EXCLUSIVE for the catalog write. Every
-- write of a searched item inserts into the queue, and each one that comes while the migration
-- waits for that lock queues behind it, so the migration waits half a second at most, as
-- 20261201082432 does on the same writes, and the runner applies it again after a lock timeout
-- while its retry budget holds (pgmigrate.LockTimeoutRetryBudget).
set local lock_timeout = '500ms';

create function search_items_queue_notify() returns trigger
  language plpgsql as $$
begin
  if exists (select from search_items_queue_added) then
    perform pg_notify('dispatch_events', '');
  end if;
  return null;
end
$$;

create trigger search_items_queue_notify after insert on search_items_queue
  referencing new table as search_items_queue_added
  for each statement execute function search_items_queue_notify();
