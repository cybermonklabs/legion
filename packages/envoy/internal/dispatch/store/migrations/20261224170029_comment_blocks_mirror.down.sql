-- The rollback an operator runs by hand: a moved post's comment blocks no longer reach its message.
drop trigger comment_blocks_mirror on comment_blocks;
drop function comment_blocks_mirror();
