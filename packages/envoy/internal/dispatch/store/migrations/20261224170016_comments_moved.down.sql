-- The rollback an operator runs by hand: no comment is then marked a moved post, and every reader
-- of the mark reads none.
drop trigger comments_moved_mark on comments;
drop function comments_moved_mark();
alter table comments drop column moved;
