-- The rollback an operator runs by hand: a moved post's comment block mentions no longer reach its
-- message.
drop trigger comment_block_refs_mirror on comment_block_refs;
drop function comment_block_refs_mirror();
