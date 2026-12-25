-- The rollback an operator runs by hand: the drain and the fill then write the row of a comment
-- with no issue and no document again. The rows the migration deleted are not written back.
drop trigger search_items_comment_owner on search_items;
drop function search_items_comment_owner();
