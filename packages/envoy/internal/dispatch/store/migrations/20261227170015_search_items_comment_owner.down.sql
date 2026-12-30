-- The rollback an operator runs by hand: the drain and the fill then write the row of a comment
-- with no issue and no document again, and the row of a message at its next write or at a new run
-- of the fill. The rows that the release pass deleted are not written back.
drop trigger search_items_comment_owner on search_items;
drop function search_items_comment_owner();
drop trigger search_items_no_message on search_items;
drop function search_items_no_message();
