-- The rollback an operator runs by hand: a moved post's store forms debt no longer reaches its other
-- side.
drop trigger refs_store_forms_owed_mirror on refs_store_forms_owed;
