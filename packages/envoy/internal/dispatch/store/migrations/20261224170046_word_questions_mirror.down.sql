-- The rollback an operator runs by hand: a question answered by a moved post no longer has its twin
-- row written.
drop trigger word_questions_mirror on word_questions;
drop function word_questions_mirror();
