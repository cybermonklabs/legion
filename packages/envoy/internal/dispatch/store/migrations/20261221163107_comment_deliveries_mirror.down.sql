-- The rollback an operator runs by hand: a moved post's attempts no longer reach its message.
drop trigger comment_deliveries_mirror on comment_deliveries;
drop function comment_deliveries_mirror();
