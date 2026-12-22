-- The rollback an operator runs by hand, once no process of a build that carries this migration
-- serves: every earlier build's search items worker drains the queue on its own one-second timer,
-- so nothing it does depends on this notification. It removes the notification this trigger adds to
-- the commit of a queue write that appends no event, the writes that took the commit lock only for
-- it. The drop holds ACCESS EXCLUSIVE on search_items_queue for its catalog write alone, which every
-- queue write waits behind; under the lock timeout below it gives up with 55P03, and the whole
-- script, which runs as one transaction, can simply be run again. It also takes the migration's
-- version off schema_migrations, so the next boot of any build that carries the migration applies
-- it again through the migration runner, with the runner's own lock timeout and retries.
begin;
set local lock_timeout = '2s';
drop trigger if exists search_items_queue_notify on search_items_queue;
drop function if exists search_items_queue_notify();
delete from schema_migrations where version = 20261222114401;
commit;
