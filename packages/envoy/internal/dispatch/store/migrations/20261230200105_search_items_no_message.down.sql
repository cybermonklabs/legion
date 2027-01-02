-- The rollback an operator runs by hand: the drain of the release before this one then writes the row
-- of a message at its next write. The rows that the release pass and the trigger deleted are written
-- back only where an operator queues their items (docs/site, server/search.md).
drop trigger search_items_no_message on search_items;
drop function search_items_no_message();
delete from public.schema_migrations where version = 20261230200105;
