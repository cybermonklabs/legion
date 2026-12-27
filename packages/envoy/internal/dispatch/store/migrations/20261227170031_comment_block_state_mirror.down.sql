-- The rollback an operator runs by hand: a moved post's comment block state no longer reaches its
-- message, and a comment with no issue and no document may owe windows again.
drop trigger comment_block_state_owner on comment_block_state;
drop function comment_block_state_owner();
drop trigger comment_block_state_mirror on comment_block_state;
drop function comment_block_state_mirror();
