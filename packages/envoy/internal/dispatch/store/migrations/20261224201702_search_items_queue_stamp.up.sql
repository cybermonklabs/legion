-- At the commit of a transaction that queued rows of search_items_queue, one notice to the
-- committing session for each such row the transaction still holds, naming the row's kind and item
-- id, sent only to a session that set dispatch.search_write_stamps to on. The store's pools set it
-- in each connection's startup message (store.Open), and on the notices of a commit the process
-- logs, once that commit has returned, one line for each item with the time it returned
-- (store.SearchWriteCommittedLine); the worker logs the time its batch that took the item committed
-- (store.SearchWriteTakenLine), and the difference is how long the keyword index took to answer the
-- write.
--
-- Every write of a searched item queues its row inside the writer's transaction, through the six
-- row triggers of 20261201082432, whatever statement made it and whether or not it appends an
-- event, so the queue's inserts are the one place every such write passes. The trigger is a
-- deferred constraint trigger, which fires at the commit for each row its transaction inserted and
-- did not roll back, so a row queued in a savepoint that rolled back, or in a transaction that
-- rolls back, sends nothing. Its WHEN clause is evaluated as the row is inserted, so a session
-- that did not set the setting, an operator's or one of the release before, queues no trigger
-- event and is sent no notice. The notice is sent to the committing session alone: the server
-- logs it only at log_min_messages notice or lower, and its default is warning.
--
-- The trigger writes no row and notifies no channel.
--
-- Creating the trigger takes search_items_queue's SHARE ROW EXCLUSIVE for the catalog write. Every
-- write of a searched item inserts into the queue, and each one that comes while the migration
-- waits for that lock queues behind it, so the migration waits half a second at most, as
-- 20261222175301 does on the same writes, and the runner applies it again after a lock timeout
-- while its retry budget holds (pgmigrate.LockTimeoutRetryBudget).
set local lock_timeout = '500ms';

create function search_items_queue_stamp() returns trigger
  language plpgsql as $$
begin
  raise notice using message = 'dispatch: queued a searchable item', detail = new.kind || ' ' || new.item_id;
  return null;
end
$$;

create constraint trigger search_items_queue_stamp after insert on search_items_queue
  deferrable initially deferred
  for each row
  when (pg_catalog.current_setting('dispatch.search_write_stamps', true) = 'on')
  execute function search_items_queue_stamp();
