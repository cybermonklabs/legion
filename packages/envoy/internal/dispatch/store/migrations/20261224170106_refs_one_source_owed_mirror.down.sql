-- The rollback an operator runs by hand: a moved post's one-source debt no longer reaches its other
-- side.
drop trigger refs_one_source_owed_mirror on refs_one_source_owed;
