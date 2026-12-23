-- The rollback an operator runs by hand: a moved post's reference grammar debt no longer reaches its
-- other side.
drop trigger refs_grammar_owed_mirror on refs_grammar_owed;
