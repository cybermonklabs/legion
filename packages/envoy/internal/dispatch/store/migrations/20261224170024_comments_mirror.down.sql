-- The rollback an operator runs by hand: a write of a moved post's comment no longer reaches its
-- message.
drop trigger comments_mirror on comments;
drop function comments_mirror();
