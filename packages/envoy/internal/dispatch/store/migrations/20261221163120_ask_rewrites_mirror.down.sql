-- The rollback an operator runs by hand: a rewrite's side question is no longer named on both of its
-- columns.
drop trigger ask_rewrites_mirror on ask_rewrites;
drop function ask_rewrites_mirror();
