-- The rollback an operator runs by hand: no comment is then marked as the comment of a message, and
-- every reader of the mark reads none.
-- Run it after those of 20261230200106 and 20261230200104: their functions name the column, so while
-- their triggers stand, each write that fires one fails.
-- It also deletes the version row of 20261230200120, which lets dispatch_reader read the column, so
-- the next upgrade grants that again.
alter table comments drop column moved;
delete from public.schema_migrations where version in (20261230200016, 20261230200120);
