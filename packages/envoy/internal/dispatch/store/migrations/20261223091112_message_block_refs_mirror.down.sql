-- The rollback an operator runs by hand: a message's block mentions no longer reach its comment.
drop trigger message_block_refs_mirror on message_block_refs;
drop function message_block_refs_mirror();
