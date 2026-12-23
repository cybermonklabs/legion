-- The rollback an operator runs by hand: a message's attempts no longer reach its comment.
drop trigger message_deliveries_mirror on message_deliveries;
drop function message_deliveries_mirror();
