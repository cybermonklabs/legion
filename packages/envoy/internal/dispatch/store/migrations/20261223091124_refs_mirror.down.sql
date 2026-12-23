-- The rollback an operator runs by hand: a moved post's own references no longer reach its other
-- side.
drop trigger refs_mirror on refs;
drop function refs_mirror();
