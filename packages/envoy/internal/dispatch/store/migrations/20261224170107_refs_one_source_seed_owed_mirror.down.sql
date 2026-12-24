-- The rollback an operator runs by hand: a moved post's one-source bootstrap debt no longer reaches
-- its other side.
drop trigger refs_one_source_seed_owed_mirror on refs_one_source_seed_owed;
