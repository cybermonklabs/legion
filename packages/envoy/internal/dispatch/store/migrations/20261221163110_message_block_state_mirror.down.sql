-- The rollback an operator runs by hand: a message's block state no longer reaches its comment.
drop trigger message_block_state_mirror on message_block_state;
drop function message_block_state_mirror();
