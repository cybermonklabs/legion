-- The rollback an operator runs by hand: it removes the notice each commit that queued a row of
-- search_items_queue sends a session of the store's pools, and with it the lines those processes
-- write on it; no build depends on the notice for anything else. The drop holds ACCESS EXCLUSIVE
-- on search_items_queue for its catalog write alone, which every queue write waits behind; under the
-- lock timeout below it gives up with 55P03, and the script can simply be run again. It also takes
-- the migration's version off schema_migrations, so the next boot of any build that carries the
-- migration applies it again through the migration runner.
-- Run with psql -v ON_ERROR_STOP=1 --single-transaction -f <file>.
set local lock_timeout = '2s';
drop trigger if exists search_items_queue_stamp on search_items_queue;
drop function if exists search_items_queue_stamp();
delete from schema_migrations where version = 20261224201702;
