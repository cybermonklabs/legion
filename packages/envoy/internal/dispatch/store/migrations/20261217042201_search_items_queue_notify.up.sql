-- A statement that queues a row of search_items_queue notifies dispatch_search_items_owed
-- (store.SearchItemsQueueChannel) at its commit, once whatever number of rows it queued, and a
-- statement that queued none notifies nothing. The worker that drains the queue
-- (api.RunSearchItemsWorker) waits on that channel between its passes; its pass at boot and its
-- pass after each LISTEN of the listener hub drain what was queued while no process listened.
--
-- The trigger reads the rows its statement inserted through a transition table, since a statement
-- trigger fires for a statement that inserted no row too. Every queue row is inserted by one of
-- 20261201082432's row triggers inside the writer's transaction, whichever build wrote it, so the
-- release before, which never listens on the channel, notifies too and changes in nothing else.
-- Postgres folds the notifications of one transaction on one channel with one payload into one.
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
    perform pg_notify('dispatch_search_items_owed', '');
  end if;
  return null;
end
$$;

create trigger search_items_queue_notify after insert on search_items_queue
  referencing new table as search_items_queue_added
  for each statement execute function search_items_queue_notify();
