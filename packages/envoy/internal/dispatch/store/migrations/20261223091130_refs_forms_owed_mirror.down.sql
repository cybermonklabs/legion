-- The rollback an operator runs by hand: a moved post's forms debt no longer reaches its other side.
drop trigger refs_forms_owed_mirror on refs_forms_owed;
