-- The rollback an operator runs by hand: a moved post's block grammar debt no longer reaches its
-- other side.
drop trigger block_grammar_owed_mirror on block_grammar_owed;
