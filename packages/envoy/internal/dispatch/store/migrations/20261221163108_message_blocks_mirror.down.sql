-- The rollback an operator runs by hand: a message's blocks no longer reach its comment.
drop trigger message_blocks_mirror on message_blocks;
drop function message_blocks_mirror();
