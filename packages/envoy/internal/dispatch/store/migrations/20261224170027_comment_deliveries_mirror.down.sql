-- The rollback an operator runs by hand: a moved post's attempts no longer reach its message, and
-- no check holds their addresses.
drop trigger comment_deliveries_attempt_pair on comment_deliveries;
drop trigger comment_deliveries_mirror on comment_deliveries;
drop function comment_deliveries_mirror();
