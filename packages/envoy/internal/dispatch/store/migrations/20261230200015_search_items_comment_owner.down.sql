-- The rollback an operator runs by hand: the drain of the release before this one then writes the row
-- of a comment with no issue and no document again, where a row of the queue names it.
drop trigger search_items_comment_owner on search_items;
drop function search_items_comment_owner();
delete from public.schema_migrations where version = 20261230200015;
