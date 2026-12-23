-- The rollback an operator runs by hand: a moved post's comment block state no longer reaches its
-- message.
drop trigger comment_block_state_mirror on comment_block_state;
drop function comment_block_state_mirror();
