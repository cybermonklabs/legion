-- The rollback an operator runs by hand: a moved post's result forms debt no longer reaches its other
-- side.
drop trigger refs_result_forms_owed_mirror on refs_result_forms_owed;
