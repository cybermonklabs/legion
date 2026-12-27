-- The rollback an operator runs by hand: no comment is then marked as the comment of a message, and
-- every reader of the mark reads none.
alter table comments drop column moved;
