-- The rollback an operator runs by hand: the drain of the release before this one then writes the row
-- of a message at its next write, and a new run of its fill writes them all. The rows that the
-- release pass and the trigger deleted are not written back.
drop trigger search_items_no_message on search_items;
drop function search_items_no_message();
