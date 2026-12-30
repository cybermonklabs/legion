-- The rollback an operator runs by hand: the walk of the direct posts starts again from the first
-- post once the table is back.
-- It also deletes the version row of 20261230200120, which lets dispatch_reader read the table, so
-- the next upgrade grants that again.
drop table comment_parties_cursor;
delete from public.schema_migrations where version in (20261230200059, 20261230200120);
