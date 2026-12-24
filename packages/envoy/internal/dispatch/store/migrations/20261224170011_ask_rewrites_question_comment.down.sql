-- The rollback an operator runs by hand: a rewrite whose side question is a comment then names
-- none.
alter table ask_rewrites drop column question_comment;
