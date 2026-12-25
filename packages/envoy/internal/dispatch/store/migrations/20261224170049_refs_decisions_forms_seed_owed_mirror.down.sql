-- The rollback an operator runs by hand: a moved post's Decisions bootstrap debt no longer reaches
-- its other side.
drop trigger refs_decisions_forms_seed_owed_mirror on refs_decisions_forms_seed_owed;
